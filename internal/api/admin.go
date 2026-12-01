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
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/blagojsk/ginkgo/internal/auth"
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
	api.HandleFunc("GET /admin/api/orgs", s.adminOrgs)
	api.HandleFunc("POST /admin/api/orgs", s.adminCreateOrg)
	api.HandleFunc("GET /admin/api/orgs/{org}", s.adminOrg)
	api.HandleFunc("POST /admin/api/orgs/{org}/members", s.adminSetOrgMember)
	api.HandleFunc("DELETE /admin/api/orgs/{org}/members/{user}", s.adminRemoveOrgMember)
	api.HandleFunc("POST /admin/api/orgs/{org}/workspaces", s.adminCreateWorkspace)
	api.HandleFunc("POST /admin/api/workspaces/{org}/{ws}/members", s.adminSetWorkspaceMember)
	api.HandleFunc("DELETE /admin/api/workspaces/{org}/{ws}/members/{user}", s.adminRemoveWorkspaceMember)
	api.HandleFunc("GET /admin/api/users", s.adminUsers)
	api.HandleFunc("POST /admin/api/users", s.adminCreateUser)
	api.HandleFunc("GET /admin/api/keys", s.adminKeys)
	api.HandleFunc("POST /admin/api/keys", s.adminCreateKey)
	api.HandleFunc("POST /admin/api/keys/{id}/revoke", s.adminRevokeKey)
	api.HandleFunc("GET /admin/api/memories", s.adminMemories)
	api.HandleFunc("GET /admin/api/memories/{id}", s.adminGet)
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
	st, err := s.Store.Stats(r.Context(), r.URL.Query().Get("org"), days)
	s.respond(w, http.StatusOK, st, err)
}

func (s *Server) adminOrgs(w http.ResponseWriter, r *http.Request) {
	orgs, err := s.Store.ListOrgs(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"orgs": orgs}, err)
}

func (s *Server) adminOrg(w http.ResponseWriter, r *http.Request) {
	o, err := s.Store.GetOrg(r.Context(), r.PathValue("org"))
	s.respond(w, http.StatusOK, o, err)
}

type nameIn struct {
	Slug   string `json:"slug"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	User   string `json:"user"`
	Role   string `json:"role"`
	Owner  string `json:"owner"`
}

func (s *Server) adminCreateOrg(w http.ResponseWriter, r *http.Request) {
	var in nameIn
	if decode(w, r, &in) {
		o, err := s.Store.CreateOrg(r.Context(), in.Slug, in.Name)
		s.respond(w, http.StatusCreated, o, err)
	}
}

func (s *Server) adminSetOrgMember(w http.ResponseWriter, r *http.Request) {
	var in nameIn
	if decode(w, r, &in) {
		err := s.Store.SetOrgMember(r.Context(), r.PathValue("org"), strings.TrimPrefix(in.User, "@"), in.Role)
		s.respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
	}
}

func (s *Server) adminRemoveOrgMember(w http.ResponseWriter, r *http.Request) {
	err := s.Store.RemoveOrgMember(r.Context(), r.PathValue("org"), r.PathValue("user"))
	s.respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func (s *Server) adminCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	var in nameIn
	if decode(w, r, &in) {
		ws, err := s.Store.CreateWorkspace(r.Context(), r.PathValue("org")+"/"+in.Slug, in.Name)
		s.respond(w, http.StatusCreated, ws, err)
	}
}

func (s *Server) adminSetWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	var in nameIn
	if decode(w, r, &in) {
		err := s.Store.SetWorkspaceMember(r.Context(), r.PathValue("org")+"/"+r.PathValue("ws"), strings.TrimPrefix(in.User, "@"), in.Role)
		s.respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
	}
}

func (s *Server) adminRemoveWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	err := s.Store.RemoveWorkspaceMember(r.Context(), r.PathValue("org")+"/"+r.PathValue("ws"), r.PathValue("user"))
	s.respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request) {
	us, err := s.Store.ListUsers(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"users": us}, err)
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	var in nameIn
	if decode(w, r, &in) {
		u, err := s.Store.CreateUser(r.Context(), in.Handle, in.Name)
		s.respond(w, http.StatusCreated, u, err)
	}
}

func (s *Server) adminKeys(w http.ResponseWriter, r *http.Request) {
	ks, err := s.Auth.ListKeys(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"keys": ks}, err)
}

// adminCreateKey: owner "@handle" makes a user key, "org" an org key,
// "org/workspace" a workspace-pinned org key.
func (s *Server) adminCreateKey(w http.ResponseWriter, r *http.Request) {
	var in nameIn
	if !decode(w, r, &in) {
		return
	}
	var (
		k   *auth.Key
		key string
		err error
	)
	if h, ok := strings.CutPrefix(strings.TrimSpace(in.Owner), "@"); ok {
		k, key, err = s.Auth.CreateUserKey(r.Context(), h, in.Name)
	} else {
		k, key, err = s.Auth.CreateOrgKey(r.Context(), in.Owner, in.Name)
	}
	s.respond(w, http.StatusCreated, map[string]any{"key": k, "secret": key}, err)
}

func (s *Server) adminRevokeKey(w http.ResponseWriter, r *http.Request) {
	err := s.Auth.RevokeKey(r.Context(), r.PathValue("id"))
	s.respond(w, http.StatusOK, map[string]bool{"revoked": true}, err)
}

func operatorFilter(r *http.Request) store.OperatorFilter {
	q := r.URL.Query()
	f := store.OperatorFilter{Org: q.Get("org"), Workspace: q.Get("workspace"), Layer: q.Get("layer"),
		Tag: q.Get("tag"), Text: q.Get("q"), Before: q.Get("before")}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	return f
}

func (s *Server) adminMemories(w http.ResponseWriter, r *http.Request) {
	ms, err := s.Store.SharedList(r.Context(), operatorFilter(r))
	s.respond(w, http.StatusOK, map[string]any{"memories": ms}, err)
}

func (s *Server) adminGet(w http.ResponseWriter, r *http.Request) {
	m, err := s.Store.SharedGet(r.Context(), r.PathValue("id"))
	s.respond(w, http.StatusOK, m, err)
}

func (s *Server) adminUpdate(w http.ResponseWriter, r *http.Request) {
	var p store.Patch
	if decode(w, r, &p) {
		m, err := s.Store.SharedUpdate(r.Context(), r.PathValue("id"), p)
		s.respond(w, http.StatusOK, m, err)
	}
}

func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.SharedDelete(r.Context(), r.PathValue("id")); err != nil {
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
	g, err := s.Store.Graph(r.Context(), operatorFilter(r), n)
	s.respond(w, http.StatusOK, g, err)
}
