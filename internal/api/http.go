// Package api exposes the store over a JSON HTTP API (/v1) and over MCP
// (/mcp). Both are thin: all access rules live in package store.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
)

const maxBody = 128 << 10 // 128 KiB: 64 KiB content + metadata + JSON overhead

type Server struct {
	Store   *store.Store
	Auth    *auth.Auth
	Log     *slog.Logger
	Version string
	// AdminToken enables the management UI at /admin. Empty = disabled.
	AdminToken string
}

type ctxKey struct{}

func principalFrom(ctx context.Context) *store.Principal {
	p, _ := ctx.Value(ctxKey{}).(*store.Principal)
	return p
}

// WorkspaceHeader sets a default workspace context for every call, so an
// agent's MCP config can fix it once per project.
const WorkspaceHeader = "X-Ginkgo-Workspace"

func workspaceOr(r *http.Request, v string) string {
	if v != "" {
		return v
	}
	return r.Header.Get(WorkspaceHeader)
}

// Handler returns the full router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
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
	if s.AdminToken != "" {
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
			w.Header().Set("WWW-Authenticate", `Bearer realm="ginkgo"`)
			writeErr(w, http.StatusUnauthorized, "missing bearer token")
			return
		}
		p, err := s.Auth.Verify(r.Context(), key)
		if err != nil {
			if errors.Is(err, auth.ErrUnauthorized) {
				writeErr(w, http.StatusUnauthorized, err.Error())
			} else {
				s.fail(w, err)
			}
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	me, err := s.Store.Me(r.Context(), principalFrom(r.Context()))
	s.respond(w, http.StatusOK, me, err)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in store.NewMemory
	if !decode(w, r, &in) {
		return
	}
	in.Workspace = workspaceOr(r, in.Workspace)
	m, err := s.Store.Create(r.Context(), principalFrom(r.Context()), in)
	s.respond(w, http.StatusCreated, m, err)
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	m, err := s.Store.Get(r.Context(), principalFrom(r.Context()), r.PathValue("id"))
	s.respond(w, http.StatusOK, m, err)
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	var p store.Patch
	if !decode(w, r, &p) {
		return
	}
	m, err := s.Store.Update(r.Context(), principalFrom(r.Context()), r.PathValue("id"), p)
	s.respond(w, http.StatusOK, m, err)
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	err := s.Store.Delete(r.Context(), principalFrom(r.Context()), r.PathValue("id"))
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.respond(w, 0, nil, err)
}

func (s *Server) promote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Layer     string `json:"layer"`
		Workspace string `json:"workspace"`
		Org       string `json:"org"`
	}
	if !decode(w, r, &in) {
		return
	}
	m, err := s.Store.Promote(r.Context(), principalFrom(r.Context()), r.PathValue("id"), in.Layer, workspaceOr(r, in.Workspace), in.Org)
	s.respond(w, http.StatusCreated, m, err)
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	q := store.Query{
		Text:            qs.Get("q"),
		Workspace:       workspaceOr(r, qs.Get("workspace")),
		Layers:          qs["layer"],
		Tags:            qs["tag"],
		Key:             qs.Get("key"),
		Before:          qs.Get("before"),
		All:             qs.Get("all") == "true",
		IncludeShadowed: qs.Get("include_shadowed") == "true",
	}
	q.Limit, _ = strconv.Atoi(qs.Get("limit"))
	ms, err := s.Store.Search(r.Context(), principalFrom(r.Context()), q)
	s.respond(w, http.StatusOK, map[string]any{"memories": ms}, err)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	var q store.Query
	if !decode(w, r, &q) {
		return
	}
	q.Workspace = workspaceOr(r, q.Workspace)
	ms, err := s.Store.Search(r.Context(), principalFrom(r.Context()), q)
	s.respond(w, http.StatusOK, map[string]any{"memories": ms}, err)
}

func (s *Server) respond(w http.ResponseWriter, status int, v any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, v)
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrInvalid), errors.Is(err, auth.ErrBadRequest):
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "bad request\n"))
	case errors.Is(err, store.ErrForbidden):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		s.fail(w, err)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.Log.Error("request failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		}
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
