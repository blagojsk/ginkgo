package api

import (
	"testing"
	"time"
)

// TestSessionsExpire: a session ends after sessionTTL, and an expired one is
// forgotten the next time anyone signs in.
func TestSessionsExpire(t *testing.T) {
	s := newSessions()
	now := time.Now()
	s.now = func() time.Time { return now }
	old := s.create()
	if !s.valid(old) {
		t.Fatal("a new session is not valid")
	}
	now = now.Add(sessionTTL + time.Second)
	if s.valid(old) {
		t.Error("an expired session is still valid")
	}
	fresh := s.create()
	if _, kept := s.m[old]; kept || !s.valid(fresh) {
		t.Errorf("after signing in again: %v", s.m)
	}
}
