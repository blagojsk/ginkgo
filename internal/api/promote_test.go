package api_test

import (
	"testing"

	"github.com/blagojsk/ginkgo/internal/store"
)

func (e *env) promote(key, id string, body map[string]string) store.Memory {
	e.t.Helper()
	var out store.Memory
	if c := e.do(key, "POST", "/v1/memories/"+id+"/promote", body, &out); c != 201 {
		e.t.Fatalf("promote %s: %d", id, c)
	}
	return out
}

// TestPromoteKeepsAuthor: a promoted copy is still the original author's
// memory, and says who promoted it.
func TestPromoteKeepsAuthor(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	ws := "acme/payments"
	byBob := e.remember(w.bob, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "refunds go through the ledger",
		Key: "refunds.path"})
	byKey := e.remember(w.payKey, store.NewMemory{Layer: "workspace", Workspace: ws, Content: "deploys freeze on fridays"})

	up := e.promote(w.ana, byBob.ID, map[string]string{"layer": "org", "workspace": ws})
	if up.Author != "bob" || up.PromotedBy != "ana" || up.Layer != "org" || up.Key == nil || *up.Key != "refunds.path" {
		t.Errorf("promoted by ana: %+v", up)
	}
	if up := e.promote(w.ana, byKey.ID, map[string]string{"layer": "org", "workspace": ws}); up.Author != "test" ||
		up.PromotedBy != "ana" {
		t.Errorf("a key's memory promoted by ana: %+v", up)
	}
	var got store.Memory
	if e.do(w.bob, "GET", "/v1/memories/"+up.ID, nil, &got); got.Author != "bob" || got.PromotedBy != "ana" {
		t.Errorf("get the promoted copy: %+v", got)
	}

	// Writing the key again replaces the copy with ana's own memory, so it no
	// longer names a promoter; promoting again restores bob's.
	own := e.remember(w.ana, store.NewMemory{Layer: "org", Workspace: ws, Content: "refunds: see the runbook",
		Key: "refunds.path"})
	if own.ID != up.ID || own.Author != "ana" || own.PromotedBy != "" {
		t.Errorf("ana's own write over the copy: %+v", own)
	}
	if again := e.promote(w.ana, byBob.ID, map[string]string{"layer": "org", "workspace": ws}); again.ID != up.ID ||
		again.Author != "bob" || again.PromotedBy != "ana" || again.Content != byBob.Content {
		t.Errorf("promoted again: %+v", again)
	}

	// A memory written directly names no promoter.
	if byBob.PromotedBy != "" || byBob.Author != "bob" {
		t.Errorf("direct write: %+v", byBob)
	}
}
