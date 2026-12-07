package store_test

import (
	"context"
	"testing"

	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

// TestConcurrentFirstWrites: a first write that races another for the same
// new scope, or the same new personal workspace, waits for it and then uses
// the row it committed.
func TestConcurrentFirstWrites(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct {
		name, held, scope string
		in                store.NewMemory
	}{
		{"scope", `INSERT INTO scopes (kind, user_id) VALUES ('user', $1::uuid)`, "@ana",
			store.NewMemory{Layer: "user", Content: "x"}},
		{"personal workspace", `INSERT INTO workspaces (owner_user_id, slug) VALUES ($1::uuid, 'race')`,
			"@ana in ~/race", store.NewMemory{Layer: "user@workspace", Workspace: "~/race", Content: "x"}},
	} {
		tx, err := w.pool.Begin(ctx)
		testdb.Must(t, err)
		_, err = tx.Exec(ctx, c.held, w.ana.UserID)
		testdb.Must(t, err)
		type result struct {
			m   *store.Memory
			err error
		}
		done := make(chan result, 1)
		go func() {
			m, err := w.st.Create(ctx, w.ana, c.in)
			done <- result{m, err}
		}()
		testdb.WaitForLock(t, w.pool)
		testdb.Must(t, tx.Commit(ctx))
		if r := <-done; r.err != nil || r.m.Scope != c.scope {
			t.Errorf("%s: %+v %v", c.name, r.m, r.err)
		}
	}
}

// TestCreateIsAllOrNothing: whichever query fails, a create that returns an
// error leaves no memory, scope or workspace behind, so retrying it cannot
// write twice.
func TestCreateIsAllOrNothing(t *testing.T) {
	w := newWorld(t)
	rows := func() (n int) {
		testdb.Must(t, w.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM memories) + (SELECT count(*) FROM scopes)
			+ (SELECT count(*) FROM workspaces)`).Scan(&n))
		return n
	}
	before := rows()
	unchanged := func(failed int) {
		if n := rows(); n != before {
			t.Errorf("query %d failed, yet %d rows were written", failed, n-before)
		}
	}
	for name, in := range map[string]store.NewMemory{
		"in a new personal workspace": {Layer: "user@workspace", Workspace: "~/fresh", Content: "x"},
		"in a new scope":              {Layer: "user", Content: "x"},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.Sweep(t, func(ctx context.Context) error {
				w.st.InvalidateAccess()
				_, err := w.st.Create(ctx, w.ana, in)
				return err
			}, unchanged)
			before = rows()
		})
	}
}
