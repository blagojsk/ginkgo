package api

import (
	"net/http"
	"strconv"

	"github.com/blagojsk/ginkgo/internal/store"
)

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	me, err := s.Store.Me(r.Context(), principalFrom(r.Context()))
	s.respond(w, http.StatusOK, me, err)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var in store.NewMemory
	if err := decode(r, &in); err != nil {
		s.writeError(w, err)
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
	if err := decode(r, &p); err != nil {
		s.writeError(w, err)
		return
	}
	m, err := s.Store.Update(r.Context(), principalFrom(r.Context()), r.PathValue("id"), p)
	s.respond(w, http.StatusOK, m, err)
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.Delete(r.Context(), principalFrom(r.Context()), r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) promote(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Layer     string `json:"layer"`
		Workspace string `json:"workspace"`
		Org       string `json:"org"`
	}
	if err := decode(r, &in); err != nil {
		s.writeError(w, err)
		return
	}
	m, err := s.Store.Promote(r.Context(), principalFrom(r.Context()), r.PathValue("id"), in.Layer,
		workspaceOr(r, in.Workspace), in.Org)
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
	q.Limit, _ = strconv.Atoi(qs.Get("limit")) // anything unparsable means the default
	ms, err := s.Store.Search(r.Context(), principalFrom(r.Context()), q)
	s.respond(w, http.StatusOK, map[string]any{"memories": ms}, err)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	var q store.Query
	if err := decode(r, &q); err != nil {
		s.writeError(w, err)
		return
	}
	q.Workspace = workspaceOr(r, q.Workspace)
	ms, err := s.Store.Search(r.Context(), principalFrom(r.Context()), q)
	s.respond(w, http.StatusOK, map[string]any{"memories": ms}, err)
}
