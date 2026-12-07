package api

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const sessionTTL = 12 * time.Hour

// sessions are the operator's signed-in browser sessions, kept in memory.
type sessions struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[string]time.Time
}

func newSessions() *sessions { return &sessions{now: time.Now, m: map[string]time.Time{}} }

func (s *sessions) create() string {
	var b [32]byte
	rand.Read(b[:]) // never fails: crypto/rand crashes the program instead
	id := base64.RawURLEncoding.EncodeToString(b[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, exp := range s.m { // opportunistic cleanup
		if now.After(exp) {
			delete(s.m, k)
		}
	}
	s.m[id] = now.Add(sessionTTL)
	return id
}

func (s *sessions) valid(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[id]
	return ok && s.now().Before(exp)
}

func (s *sessions) drop(id string) {
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}
