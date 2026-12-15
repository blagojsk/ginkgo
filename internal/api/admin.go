package api

// Management UI and its API, mounted under /admin when an admin token or a
// sign-in provider is configured. An operator signs in with Google or GitHub
// (users marked operator) or with the admin token, the way in before any
// sign-in is set up. The token is exchanged for a random in-memory session,
// a sign-in for a database session; both ride in an HttpOnly,
// SameSite=Strict cookie. Agent API keys don't work here, and the
// admin cookie does nothing on /v1, /mcp or /app (/v1 and /mcp read only the
// bearer header; /app has its own cookie). Users browse their own memories at
// /app (app.go), never through this API.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"time"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/store"
)

//go:embed ui
var uiFiles embed.FS

const (
	sessionCookie = "ginkgo_admin"
	// MinAdminTokenLen guards against guessable tokens; enforced at startup.
	MinAdminTokenLen = 32
	// loginDelay slows down guessing the admin token.
	loginDelay = 400 * time.Millisecond
)

const csp = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; " +
	"connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// operatorKey carries the principal of an operator's signed-in session; an
// admin-token session has none.
type operatorKey struct{}

func (s *Server) adminHandler() http.Handler {
	sess := newSessions()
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
	api.HandleFunc("POST /admin/api/users/{user}/sign-ins", s.adminLinkSignIn)
	api.HandleFunc("DELETE /admin/api/users/{user}/sign-ins/{provider}", s.adminUnlinkSignIn)
	api.HandleFunc("POST /admin/api/users/{user}/operator", s.adminSetOperator)
	api.HandleFunc("GET /admin/api/keys", s.adminKeys)
	api.HandleFunc("POST /admin/api/keys", s.adminCreateKey)
	api.HandleFunc("POST /admin/api/keys/{id}/revoke", s.adminRevokeKey)
	api.HandleFunc("GET /admin/api/memories", s.adminMemories)
	api.HandleFunc("GET /admin/api/memories/{id}", s.adminGet)
	api.HandleFunc("PATCH /admin/api/memories/{id}", s.adminUpdate)
	api.HandleFunc("DELETE /admin/api/memories/{id}", s.adminDelete)
	api.HandleFunc("GET /admin/api/graph", s.adminGraph)
	api.HandleFunc("GET /admin/api/session", func(w http.ResponseWriter, r *http.Request) {
		who := map[string]string{"via": "admin token"}
		if p, ok := r.Context().Value(operatorKey{}).(*store.Principal); ok {
			who = map[string]string{"via": "sign-in", "handle": p.Handle}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.Version, "who": who})
	})

	mux := http.NewServeMux()
	mux.Handle("/admin/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := cookieValue(r, sessionCookie)
		if _, ok := sess.get(v); !ok {
			p, err := s.Auth.VerifySession(r.Context(), v)
			if err == nil && !p.Operator || errors.Is(err, apperr.ErrUnauthorized) {
				err = errNotSignedIn
			}
			if err != nil {
				s.writeError(w, err)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), operatorKey{}, p))
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		api.ServeHTTP(w, r)
	}))

	mux.HandleFunc("POST /admin/login", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"token"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := decode(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		got := sha256.Sum256([]byte(in.Token))
		if s.AdminToken == "" || subtle.ConstantTimeCompare(got[:], tokenHash[:]) != 1 {
			time.Sleep(loginDelay)
			s.writeError(w, apperr.New(apperr.Unauthorized, "wrong admin token", nil))
			return
		}
		setSessionCookie(w, r, sessionCookie, "/admin", sess.create([32]byte{}))
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /admin/logout", func(w http.ResponseWriter, r *http.Request) {
		v := cookieValue(r, sessionCookie)
		sess.drop(v)
		if err := s.Auth.CloseSession(r.Context(), v); err != nil {
			s.writeError(w, err)
			return
		}
		clearSessionCookie(w, sessionCookie, "/admin")
		w.WriteHeader(http.StatusNoContent)
	})

	static, _ := fs.Sub(uiFiles, "ui") // "ui" is embedded above, so Sub cannot fail
	files := http.StripPrefix("/admin/", http.FileServerFS(static))
	mux.HandleFunc("GET /admin/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "index.html")
	})
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			s.writeError(w, apperr.New(apperr.MethodNotAllowed, "method not allowed", nil))
			return
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/", http.StatusMovedPermanently)
	})

	return hardened(mux)
}
