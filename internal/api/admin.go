package api

// Management UI and its API, mounted under /admin only when an admin token
// is configured. The token is exchanged for a random server-side session in
// an HttpOnly, SameSite=Strict cookie. Agent API keys don't work here, and the
// admin cookie does nothing on /v1, /mcp or /app (/v1 and /mcp read only the
// bearer header; /app has its own cookie). Users browse their own memories at
// /app (app.go), never through this API.

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"io/fs"
	"net/http"
	"time"

	"github.com/blagojsk/ginkgo/internal/apperr"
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

	mux := http.NewServeMux()
	mux.Handle("/admin/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sess.get(cookieValue(r, sessionCookie)); !ok {
			s.writeError(w, apperr.New(apperr.Unauthorized, "not signed in", nil))
			return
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
		if subtle.ConstantTimeCompare(got[:], tokenHash[:]) != 1 {
			time.Sleep(loginDelay)
			s.writeError(w, apperr.New(apperr.Unauthorized, "wrong admin token", nil))
			return
		}
		setSessionCookie(w, r, sessionCookie, "/admin", sess.create([32]byte{}))
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /admin/logout", func(w http.ResponseWriter, r *http.Request) {
		sess.drop(cookieValue(r, sessionCookie))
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
