// Package api exposes the store over a JSON HTTP API (/v1), over MCP (/mcp),
// to each user's own view (/app) and to the operator UI (/admin). All of them
// are thin: access rules live in package store, and errors are apperr codes
// mapped to HTTP in errors.go.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/version"
)

const maxBody = 128 << 10 // 128 KiB: 64 KiB content + metadata + JSON overhead

type Server struct {
	Store   *store.Store
	Auth    *auth.Auth
	Log     *slog.Logger
	Version string
	// AdminToken enables the management UI at /admin. Empty = disabled.
	AdminToken string
	// Providers people sign in with (docs/design/sign-in.md). With none,
	// sign-in and OAuth are off and only API keys work.
	Providers []*auth.Provider
	// PublicURL is the base URL browsers and MCP clients reach ginkgo at,
	// such as https://memory.example.com; required with a provider.
	PublicURL string
}

func (s *Server) signInEnabled() bool { return len(s.Providers) > 0 }

// WorkspaceHeader sets a default workspace context for every call, so an
// agent's MCP config can fix it once per project.
const WorkspaceHeader = "X-Ginkgo-Workspace"

func workspaceOr(r *http.Request, v string) string {
	if v != "" {
		return v
	}
	return r.Header.Get(WorkspaceHeader)
}

// build is this binary's build info, under the version the server reports.
func (s *Server) build() version.Info {
	info := version.Get()
	if s.Version != "" {
		info.Version = s.Version
	}
	return info
}

type ctxKey struct{}

func principalFrom(ctx context.Context) *store.Principal {
	p, _ := ctx.Value(ctxKey{}).(*store.Principal)
	return p
}

// Handler returns the full router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
	})

	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.build())
	})

	v1 := http.NewServeMux()
	v1.HandleFunc("GET /v1/me", s.me)
	v1.HandleFunc("POST /v1/memories", s.create)
	v1.HandleFunc("GET /v1/memories", s.list)
	v1.HandleFunc("GET /v1/memories/{id}", s.get)
	v1.HandleFunc("PATCH /v1/memories/{id}", s.update)
	v1.HandleFunc("DELETE /v1/memories/{id}", s.delete)
	v1.HandleFunc("POST /v1/memories/{id}/promote", s.promote)
	v1.HandleFunc("POST /v1/search", s.search)
	mux.Handle("/v1/", s.requireKey(v1))

	mux.Handle("/mcp", s.mcpHandler())
	app := s.appHandler()
	mux.Handle("/app", app)
	mux.Handle("/app/", app)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app/", http.StatusFound)
	})
	if s.signInEnabled() {
		mux.Handle("/auth/", s.signInHandler())
		oauth := s.oauthHandler()
		mux.Handle("/.well-known/", oauth)
		mux.Handle("/oauth/", oauth)
	}
	if s.AdminToken != "" || s.signInEnabled() {
		admin := s.adminHandler()
		mux.Handle("/admin", admin)
		mux.Handle("/admin/", admin)
	}
	return mux
}

func (s *Server) requireKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			challenge := `Bearer realm="ginkgo"`
			if s.signInEnabled() {
				challenge += `, resource_metadata="` + s.resourceMetadataURL() + `"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			s.writeError(w, apperr.New(apperr.Unauthorized, "missing bearer token", nil))
			return
		}
		p, err := s.Auth.Verify(r.Context(), key)
		if err != nil {
			s.writeError(w, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	})
}
