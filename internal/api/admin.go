package api

// Management UI and its API, mounted under /admin only when an admin token
// is configured. The token is exchanged for a random server-side session in
// an HttpOnly, SameSite=Strict cookie. Agent API keys don't work here, and the
// admin cookie does nothing on /v1 or /mcp (those read only the bearer header).

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/blagojsk/ginkgo/internal/store"
)

//go:embed ui
var uiFiles embed.FS

const (
	sessionCookie = "ginkgo_admin"
	sessionTTL    = 12 * time.Hour
	// MinAdminTokenLen guards against guessable tokens; enforced at startup.
	MinAdminTokenLen = 32
)

const csp = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; " +
	"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

type sessions struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (s *sessions) create() string {
	var b [32]byte
	rand.Read(b[:]) //nolint:errcheck // never fails on supported platforms
	id := base64.RawURLEncoding.EncodeToString(b[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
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
	return ok && time.Now().Before(exp)
}

func (s *sessions) drop(id string) {
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

func (s *Server) adminHandler() http.Handler {
	sess := &sessions{m: map[string]time.Time{}}
	tokenHash := sha256.Sum256([]byte(s.AdminToken))

	api := http.NewServeMux()
	api.HandleFunc("GET /admin/api/stats", s.adminStats)
	api.HandleFunc("GET /admin/api/spaces", s.adminSpaces)
	api.HandleFunc("POST /admin/api/spaces", s.adminCreateSpace)
	api.HandleFunc("GET /admin/api/agents", s.adminAgents)
	api.HandleFunc("POST /admin/api/agents", s.adminCreateAgent)
	api.HandleFunc("POST /admin/api/agents/{id}/revoke", s.adminRevoke)
	api.HandleFunc("GET /admin/api/memories", s.adminMemories)
	api.HandleFunc("GET /admin/api/memories/{id}", func(w http.ResponseWriter, r *http.Request) {
		m, err := s.Store.AdminGet(r.Context(), r.PathValue("id"))
		s.respond(w, http.StatusOK, m, err)
	})
	api.HandleFunc("PATCH /admin/api/memories/{id}", s.adminUpdate)
	api.HandleFunc("DELETE /admin/api/memories/{id}", s.adminDelete)
	api.HandleFunc("GET /admin/api/graph", s.adminGraph)
	api.HandleFunc("GET /admin/api/session", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.Version})
	})

	requireSession := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(sessionCookie)
			if err != nil || !sess.valid(c.Value) {
				writeErr(w, http.StatusUnauthorized, "not signed in")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			next.ServeHTTP(w, r)
		})
	}

	mux := http.NewServeMux()
	mux.Handle("/admin/api/", requireSession(api))

	mux.HandleFunc("POST /admin/login", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"token"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if !decode(w, r, &in) {
			return
		}
		got := sha256.Sum256([]byte(in.Token))
		if subtle.ConstantTimeCompare(got[:], tokenHash[:]) != 1 {
			time.Sleep(400 * time.Millisecond) // slow down guessing
			writeErr(w, http.StatusUnauthorized, "wrong admin token")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: sessionCookie, Value: sess.create(), Path: "/admin",
			HttpOnly: true, SameSite: http.SameSiteStrictMode,
			Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
			MaxAge: int(sessionTTL / time.Second),
		})
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /admin/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil {
			sess.drop(c.Value)
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/admin", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(http.StatusNoContent)
	})

	static, _ := fs.Sub(uiFiles, "ui")
	files := http.StripPrefix("/admin/", http.FileServerFS(static))
	mux.HandleFunc("GET /admin/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "index.html")
	})
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/", http.StatusMovedPermanently)
	})

	// Rejects cross-site POST/PATCH/DELETE (CSRF) using Sec-Fetch-Site/Origin.
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		protected.ServeHTTP(w, r)
	})
}

func (s *Server) adminStats(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days == 0 {
		days = 30
	}
	st, err := s.Store.Stats(r.Context(), r.URL.Query().Get("space"), days)
	s.respond(w, http.StatusOK, st, err)
}

func (s *Server) adminSpaces(w http.ResponseWriter, r *http.Request) {
	sp, err := s.Store.Spaces(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"spaces": sp}, err)
}

func (s *Server) adminCreateSpace(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	sp, err := s.Store.CreateSpace(r.Context(), in.Name)
	s.respond(w, http.StatusCreated, sp, err)
}

func (s *Server) adminAgents(w http.ResponseWriter, r *http.Request) {
	ag, err := s.Auth.ListAgents(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"agents": ag}, err)
}

func (s *Server) adminCreateAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Space string `json:"space"`
		Name  string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Space, in.Name = strings.TrimSpace(in.Space), strings.TrimSpace(in.Name)
	if in.Space == "" || in.Name == "" || len(in.Space) > 128 || len(in.Name) > 128 {
		writeErr(w, http.StatusBadRequest, "space and name must be 1-128 characters")
		return
	}
	a, key, err := s.Auth.CreateAgent(r.Context(), in.Space, in.Name)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		writeErr(w, http.StatusConflict, "an agent with that name already exists in this space")
		return
	}
	s.respond(w, http.StatusCreated, map[string]any{"agent": a, "key": key}, err)
}

func (s *Server) adminRevoke(w http.ResponseWriter, r *http.Request) {
	if err := s.Auth.RevokeAgentID(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

func adminFilter(r *http.Request) store.AdminFilter {
	q := r.URL.Query()
	f := store.AdminFilter{
		SpaceID: q.Get("space"), AgentID: q.Get("agent"), Visibility: q.Get("visibility"),
		Tag: q.Get("tag"), Text: q.Get("q"), Before: q.Get("before"),
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	return f
}

func (s *Server) adminMemories(w http.ResponseWriter, r *http.Request) {
	ms, err := s.Store.AdminList(r.Context(), adminFilter(r))
	s.respond(w, http.StatusOK, map[string]any{"memories": ms}, err)
}

func (s *Server) adminUpdate(w http.ResponseWriter, r *http.Request) {
	var p store.Patch
	if !decode(w, r, &p) {
		return
	}
	m, err := s.Store.AdminUpdate(r.Context(), r.PathValue("id"), p)
	s.respond(w, http.StatusOK, m, err)
}

func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.AdminDelete(r.Context(), r.PathValue("id")); err != nil {
		s.respond(w, 0, nil, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) adminGraph(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n == 0 {
		n = 300
	}
	g, err := s.Store.Graph(r.Context(), adminFilter(r), n)
	s.respond(w, http.StatusOK, g, err)
}
