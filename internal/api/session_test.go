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
	key := [32]byte{7}
	old := s.create(key)
	if got, ok := s.get(old); !ok || got != key {
		t.Fatal("a new session is not valid, or lost its key")
	}
	now = now.Add(sessionTTL + time.Second)
	if _, ok := s.get(old); ok {
		t.Error("an expired session is still valid")
	}
	fresh := s.create([32]byte{})
	if _, kept := s.m[old]; kept {
		t.Errorf("after signing in again: %v", s.m)
	}
	if _, ok := s.get(fresh); !ok {
		t.Error("a fresh session is not valid")
	}
}
