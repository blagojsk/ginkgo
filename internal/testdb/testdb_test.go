package testdb_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/testdb"
)

// fakeTB records what the helpers report instead of ending the test.
type fakeTB struct {
	testing.TB
	skipped, fatal bool
	errors         []string
}

func (f *fakeTB) Helper()        {}
func (f *fakeTB) Skip(...any)    { f.skipped = true }
func (f *fakeTB) Fatal(...any)   { f.fatal = true }
func (f *fakeTB) Cleanup(func()) {}
func (f *fakeTB) Errorf(format string, args ...any) {
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}

func TestWithoutADatabaseTheTestIsSkipped(t *testing.T) {
	t.Setenv(testdb.EnvURL, "")
	f := &fakeTB{}
	if got := testdb.URL(f); got != "" || !f.skipped {
		t.Errorf("URL without %s: %q, skipped %v", testdb.EnvURL, got, f.skipped)
	}
}

func TestMust(t *testing.T) {
	f := &fakeTB{}
	if testdb.Must(f, nil); f.fatal {
		t.Error("nil stopped the test")
	}
	if testdb.Must(f, errors.New("x")); !f.fatal {
		t.Error("an error did not stop the test")
	}
}

// TestWaitForLockGivesUp when nothing waits on a lock.
func TestWaitForLockGivesUp(t *testing.T) {
	pool := testdb.Open(t)
	f := &fakeTB{}
	if testdb.WaitForLockWithin(f, pool, 20*time.Millisecond); !f.fatal {
		t.Error("returned although nothing waited")
	}
}

// TestSweepReports: Sweep catches an operation that swallows a failure, and
// one that fails when nothing went wrong.
func TestSweepReports(t *testing.T) {
	pool := testdb.Open(t)
	query := func(ctx context.Context) error { _, err := pool.Exec(ctx, `SELECT 1`); return err }

	f := &fakeTB{}
	testdb.Sweep(f, func(ctx context.Context) error { query(ctx); return nil }) //nolint:errcheck // the point
	if !slices.Equal(f.errors, []string{"query 1 failed, but the call returned <nil>"}) {
		t.Errorf("swallowed: %v", f.errors)
	}

	f = &fakeTB{}
	runs := testdb.Sweep(f, func(ctx context.Context) error {
		if err := query(ctx); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if runs != 1 || !slices.Equal(f.errors, []string{"clean run after 1 queries: boom"}) {
		t.Errorf("failed clean run: %d %v", runs, f.errors)
	}

	if runs := testdb.Sweep(t, query); runs != 1 {
		t.Errorf("a clean operation made %d queries", runs)
	}
}
