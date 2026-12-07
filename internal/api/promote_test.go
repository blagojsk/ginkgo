package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

func (e *env) promote(key, id string, body map[string]string) store.Memory {
	e.t.Helper()
	var out store.Memory
	if c := e.do(key, "POST", "/v1/memories/"+id+"/promote", body, &out); c != 201 {
		e.t.Fatalf("promote %s: %d", id, c)
	}
	return out
}

// raw returns the JSON body of a GET, for what the decoded struct would hide.
func (e *env) body(key, path string) string {
	e.t.Helper()
	req, _ := http.NewRequest("GET", e.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	must(e.t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	must(e.t, err)
	if res.StatusCode != 200 {
		e.t.Fatalf("GET %s: %d %s", path, res.StatusCode, b)
	}
	return string(b)
}

// TestPromoteIsThePromotersCopy: a promoted copy is written by whoever
// promoted it, so they cannot put words in the original author's mouth, and
// it names its original by id only, so no author leaks to readers of the
// layer it lands in.
func TestPromoteIsThePromotersCopy(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	ctx := context.Background()
	must(t, func() error { _, err := e.st.CreateOrg(ctx, "globex", ""); return err }())
	must(t, e.st.SetOrgMember(ctx, "globex", "ana", "admin"))
	globex := e.orgKey("globex")
	_, ciKey, err := e.au.CreateOrgKey(ctx, "acme/payments", "ci-runner")
	must(t, err)

	ws := "acme/payments"
	byBob := e.remember(w.bob, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "refunds go through the ledger",
		Key: "refunds.path"})
	byCI := e.remember(ciKey, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "deploys freeze on fridays"})

	// Into another org, whose members cannot read the original.
	up := e.promote(w.ana, byBob.ID, map[string]string{"layer": "org", "org": "globex"})
	if up.Author != "ana" || up.Scope != "globex" || up.PromotedFrom == nil || *up.PromotedFrom != byBob.ID {
		t.Errorf("promoted into globex: %+v", up)
	}
	seen := e.body(globex, "/v1/memories/"+up.ID)
	var fields map[string]any
	must(t, json.Unmarshal([]byte(seen), &fields))
	if fields["author"] != "ana" || strings.Contains(seen, "bob") || fields["promoted_from"] != byBob.ID {
		t.Errorf("globex reads the copy as %s", seen)
	}
	if c := e.do(globex, "GET", "/v1/memories/"+byBob.ID, nil, nil); c != 404 {
		t.Errorf("globex reads the original: %d", c)
	}
	fromKey := e.promote(w.ana, byCI.ID, map[string]string{"layer": "org", "org": "globex"})
	if seen := e.body(globex, "/v1/memories/"+fromKey.ID); fromKey.Author != "ana" || strings.Contains(seen, "ci-runner") {
		t.Errorf("a key's memory promoted by ana: %s", seen)
	}

	// Editing the copy afterwards still says it is ana's.
	edited := "refunds skip the ledger"
	var got store.Memory
	if c := e.do(w.ana, "PATCH", "/v1/memories/"+up.ID, store.Patch{Content: &edited}, &got); c != 200 ||
		got.Author != "ana" {
		t.Fatalf("edit the copy: %d %+v", c, got)
	}
	if e.do(globex, "GET", "/v1/memories/"+up.ID, nil, &got); got.Author != "ana" || got.Content != edited {
		t.Errorf("the edited copy: %+v", got)
	}

	// A plain write over the copy's key is no longer a copy of anything.
	own := e.remember(w.ana, store.NewMemory{Layer: "org", Org: "globex", Content: "refunds: see the runbook",
		Key: "refunds.path"})
	if own.ID != up.ID || own.PromotedFrom != nil || own.Replaced == nil || !*own.Replaced {
		t.Errorf("ana's own write over the copy: %+v", own)
	}
	if byBob.PromotedFrom != nil {
		t.Errorf("a direct write names an original: %+v", byBob)
	}

	// Deleting the original leaves the copy, without the dangling id.
	if c := e.do(w.bob, "DELETE", "/v1/memories/"+byCI.ID, nil, nil); c != 204 {
		t.Fatalf("delete the original: %d", c)
	}
	var left store.Memory
	if e.do(globex, "GET", "/v1/memories/"+fromKey.ID, nil, &left); left.ID != fromKey.ID || left.PromotedFrom != nil {
		t.Errorf("the copy of a deleted memory: %+v", left)
	}
}

// TestPromoteIntoItsOwnScope is refused, and changes nothing.
func TestPromoteIntoItsOwnScope(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	status, _, b := e.raw(w.ana, "POST", "/v1/memories/"+w.payWS.ID+"/promote",
		`{"layer":"workspace","workspace":"acme/payments"}`, nil)
	if status != 400 || b.Error == nil || b.Error.Code != apperr.Invalid || b.Error.Details["reason"] != "same_scope" {
		t.Errorf("promote into its own scope: %d %+v", status, b.Error)
	}
	var got store.Memory
	if e.do(w.ana, "GET", "/v1/memories/"+w.payWS.ID, nil, &got); !got.UpdatedAt.Equal(w.payWS.UpdatedAt) ||
		got.PromotedFrom != nil {
		t.Errorf("the original after: %+v", got)
	}
}

// TestPromoteOfAMemoryDeletedMeanwhile: the original is gone by the time
// the copy is written; the promote finds nothing rather than failing.
func TestPromoteOfAMemoryDeletedMeanwhile(t *testing.T) {
	e, pool := setup(t)
	w := build(t, e)
	ctx := context.Background()
	ana, err := e.au.Verify(ctx, w.ana)
	must(t, err)
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer tx.Rollback(ctx) //nolint:errcheck // committed below
	_, err = tx.Exec(ctx, `DELETE FROM memories WHERE id = $1`, w.anaPay.ID)
	must(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := e.st.Promote(ctx, ana, w.anaPay.ID, "workspace", "acme/payments", "")
		done <- err
	}()
	testdb.WaitForLock(t, pool)
	must(t, tx.Commit(ctx))
	if err := <-done; !errors.Is(err, apperr.ErrNotFound) {
		t.Errorf("promote of a memory deleted meanwhile: %v", err)
	}
}
