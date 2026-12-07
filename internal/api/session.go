package api

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const sessionTTL = 12 * time.Hour

// sessions are signed-in browser sessions, kept in memory. Each holds the
// hash of the API key it was opened with (zero for the operator), never the
// key itself.
type sessions struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[string]session
}

type session struct {
	expires time.Time
	key     [32]byte
}

func newSessions() *sessions { return &sessions{now: time.Now, m: map[string]session{}} }

func (s *sessions) create(key [32]byte) string {
	var b [32]byte
	rand.Read(b[:]) // never fails: crypto/rand crashes the program instead
	id := base64.RawURLEncoding.EncodeToString(b[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.m { // opportunistic cleanup
		if now.After(v.expires) {
			delete(s.m, k)
		}
	}
	s.m[id] = session{expires: now.Add(sessionTTL), key: key}
	return id
}

// get returns the key hash of a live session.
func (s *sessions) get(id string) ([32]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[id]
	return v.key, ok && s.now().Before(v.expires)
}

func (s *sessions) drop(id string) {
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

// cookieValue is the named cookie's value, or "" (never a session) without it.
func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// setSessionCookie hands the browser a session id it can neither read from
// script nor send cross-site.
func setSessionCookie(w http.ResponseWriter, r *http.Request, name, path, id string) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: id, Path: path,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		MaxAge: int(sessionTTL / time.Second),
	})
}

func clearSessionCookie(w http.ResponseWriter, name, path string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: path, MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

// hardened wraps a browser-facing handler: a strict CSP, no sniffing,
// referrer or framing, and cross-site POST/PATCH/DELETE (CSRF) rejected using
// Sec-Fetch-Site/Origin. Both web UIs go through it, so their policy is one.
func hardened(next http.Handler) http.Handler {
	protected := http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		protected.ServeHTTP(w, r)
	})
}
