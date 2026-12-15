package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
)

var okBody = map[string]bool{"ok": true}

// intParam reads a numeric query parameter; absent or unparsable means def.
func intParam(r *http.Request, name string, def int) int {
	if n, err := strconv.Atoi(r.URL.Query().Get(name)); err == nil && n != 0 {
		return n
	}
	return def
}

func (s *Server) adminStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.Store.Stats(r.Context(), r.URL.Query().Get("org"), intParam(r, "days", 30))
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

// nameIn is every admin form body; each handler reads the fields it needs.
type nameIn struct {
	Slug   string `json:"slug"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	User   string `json:"user"`
	Role   string `json:"role"`
	Owner  string `json:"owner"`
	// Linking a sign-in, and the operator flag.
	Provider string `json:"provider"`
	Account  string `json:"account"`
	Operator bool   `json:"operator"`
}

// adminForm decodes the body and runs f, writing its result or error.
func (s *Server) adminForm(w http.ResponseWriter, r *http.Request, status int, f func(in nameIn) (any, error)) {
	var in nameIn
	if err := decode(r, &in); err != nil {
		s.writeError(w, err)
		return
	}
	v, err := f(in)
	s.respond(w, status, v, err)
}

func (s *Server) adminCreateOrg(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusCreated, func(in nameIn) (any, error) {
		return s.Store.CreateOrg(r.Context(), in.Slug, in.Name)
	})
}

func (s *Server) adminSetOrgMember(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusOK, func(in nameIn) (any, error) {
		return okBody, s.Store.SetOrgMember(r.Context(), r.PathValue("org"), strings.TrimPrefix(in.User, "@"), in.Role)
	})
}

func (s *Server) adminRemoveOrgMember(w http.ResponseWriter, r *http.Request) {
	err := s.Store.RemoveOrgMember(r.Context(), r.PathValue("org"), r.PathValue("user"))
	s.respond(w, http.StatusOK, okBody, err)
}

func (s *Server) adminCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusCreated, func(in nameIn) (any, error) {
		return s.Store.CreateWorkspace(r.Context(), r.PathValue("org")+"/"+in.Slug, in.Name)
	})
}

func (s *Server) adminSetWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusOK, func(in nameIn) (any, error) {
		return okBody, s.Store.SetWorkspaceMember(r.Context(), r.PathValue("org")+"/"+r.PathValue("ws"),
			strings.TrimPrefix(in.User, "@"), in.Role)
	})
}

func (s *Server) adminRemoveWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	err := s.Store.RemoveWorkspaceMember(r.Context(), r.PathValue("org")+"/"+r.PathValue("ws"), r.PathValue("user"))
	s.respond(w, http.StatusOK, okBody, err)
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request) {
	us, err := s.Store.ListUsers(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"users": us}, err)
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusCreated, func(in nameIn) (any, error) {
		return s.Store.CreateUser(r.Context(), in.Handle, in.Name)
	})
}

func (s *Server) adminLinkSignIn(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusOK, func(in nameIn) (any, error) {
		return okBody, s.Store.LinkIdentity(r.Context(), r.PathValue("user"), in.Provider, in.Account)
	})
}

func (s *Server) adminUnlinkSignIn(w http.ResponseWriter, r *http.Request) {
	err := s.Store.UnlinkIdentity(r.Context(), r.PathValue("user"), r.PathValue("provider"))
	s.respond(w, http.StatusOK, okBody, err)
}

func (s *Server) adminSetOperator(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusOK, func(in nameIn) (any, error) {
		return okBody, s.Store.SetOperator(r.Context(), r.PathValue("user"), in.Operator)
	})
}

func (s *Server) adminKeys(w http.ResponseWriter, r *http.Request) {
	ks, err := s.Auth.ListKeys(r.Context())
	s.respond(w, http.StatusOK, map[string]any{"keys": ks}, err)
}

// adminCreateKey: owner "@handle" makes a user key, "org" an org key,
// "org/workspace" a workspace-pinned org key.
func (s *Server) adminCreateKey(w http.ResponseWriter, r *http.Request) {
	s.adminForm(w, r, http.StatusCreated, func(in nameIn) (any, error) {
		var (
			k      *auth.Key
			secret string
			err    error
		)
		if h, isUser := strings.CutPrefix(strings.TrimSpace(in.Owner), "@"); isUser {
			k, secret, err = s.Auth.CreateUserKey(r.Context(), h, in.Name)
		} else {
			k, secret, err = s.Auth.CreateOrgKey(r.Context(), in.Owner, in.Name)
		}
		return map[string]any{"key": k, "secret": secret}, err
	})
}

func (s *Server) adminRevokeKey(w http.ResponseWriter, r *http.Request) {
	err := s.Auth.RevokeKey(r.Context(), r.PathValue("id"))
	s.respond(w, http.StatusOK, map[string]bool{"revoked": true}, err)
}

func operatorFilter(r *http.Request) store.OperatorFilter {
	q := r.URL.Query()
	return store.OperatorFilter{Org: q.Get("org"), Workspace: q.Get("workspace"), Layer: q.Get("layer"),
		Tag: q.Get("tag"), Text: q.Get("q"), Before: q.Get("before"), Limit: intParam(r, "limit", 0)}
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
	if err := decode(r, &p); err != nil {
		s.writeError(w, err)
		return
	}
	m, err := s.Store.SharedUpdate(r.Context(), r.PathValue("id"), p)
	s.respond(w, http.StatusOK, m, err)
}

func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.SharedDelete(r.Context(), r.PathValue("id")); err != nil {
		s.writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) adminGraph(w http.ResponseWriter, r *http.Request) {
	g, err := s.Store.Graph(r.Context(), operatorFilter(r), intParam(r, "n", 300))
	s.respond(w, http.StatusOK, g, err)
}
