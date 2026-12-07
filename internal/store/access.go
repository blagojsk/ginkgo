package store

// Access control. See docs/design/memory-model.md.
//
// A caller (Principal) plus an optional workspace context resolves to a
// scopeSet: the scopes it may read, or write. Every memory query filters on a
// scopeSet predicate built here, so isolation lives in one place:
//
//   - lookups go up, never down: a user sees org layers of orgs they belong
//     to, workspaces they are members of, and only their own personal layers;
//   - an org key sees the org layer (plus its pinned workspace), never any
//     user's memories.

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// Layer names, lowest to highest precedence (decision A1).
const (
	LayerOrg           = "org"
	LayerUser          = "user"
	LayerWorkspace     = "workspace"
	LayerUserWorkspace = "user@workspace"
)

var layerKind = map[string]string{
	LayerOrg: "org", LayerUser: "user", LayerWorkspace: "workspace", LayerUserWorkspace: "user_workspace",
}
var kindLayer = map[string]string{
	"org": LayerOrg, "user": LayerUser, "workspace": LayerWorkspace, "user_workspace": LayerUserWorkspace,
}

const precedenceSQL = `CASE s.kind WHEN 'org' THEN 1 WHEN 'user' THEN 2 WHEN 'workspace' THEN 3 ELSE 4 END`

func reason(r string) apperr.Details { return apperr.Details{"reason": r} }

// normWorkspace canonicalises a workspace reference: "acme/payments" for an
// org workspace, "~/notes" for a personal one. A bare name is rejected rather
// than guessed: silently treating "payments" as personal would hide the team's
// memories without any error.
func normWorkspace(ref string) (string, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if ref == "" {
		return "", nil
	}
	owner, slug, ok := strings.Cut(ref, "/")
	if !ok || owner == "" || slug == "" || strings.Contains(slug, "/") || len(ref) > 170 {
		return "", invalid("workspace must look like 'org/workspace', or '~/name' for a personal one",
			field("workspace", "malformed"))
	}
	return ref, nil
}

// wsContext is a resolved workspace the caller may use as context.
type wsContext struct {
	id, orgID, path string
	personal        bool
	role            string // caller's role in an org workspace (writer|reader)
}

// resolveWorkspace checks the caller may use ref as context. A user's
// personal workspace is created on first write; reading one that doesn't
// exist yet just finds nothing in it.
func (s *Store) resolveWorkspace(ctx context.Context, p *Principal, ref string, create bool) (*wsContext, error) {
	path, err := normWorkspace(ref)
	if err != nil || path == "" {
		return nil, err
	}
	if !p.isUser() {
		if p.WorkspaceID != "" && path == p.Workspace {
			return &wsContext{id: p.WorkspaceID, orgID: p.OrgID, path: path, role: "writer"}, nil
		}
		return nil, forbidden("this org key can only use its pinned workspace as context", reason("pinned_key"))
	}
	mb, err := s.membership(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	if w, ok := mb.byPath[path]; ok {
		return &wsContext{id: w.id, orgID: w.orgID, path: path, personal: w.personal, role: w.role}, nil
	}
	if !strings.HasPrefix(path, "~/") {
		return nil, forbidden("not a member of workspace "+path,
			apperr.Details{"reason": "not_member", "workspace": path})
	}
	if !create {
		return &wsContext{path: path, personal: true, role: "writer"}, nil
	}
	id, err := s.createPersonalWorkspace(ctx, p.UserID, strings.TrimPrefix(path, "~/"))
	if err != nil {
		return nil, err
	}
	return &wsContext{id: id, path: path, personal: true, role: "writer"}, nil
}

// createPersonalWorkspace returns the id of the user's workspace, creating it
// if need be. Only a creation is announced; finding it already there means
// just this process's cache was stale.
func (s *Store) createPersonalWorkspace(ctx context.Context, userID, slug string) (string, error) {
	var id string
	err := s.changeAccess(ctx, func(tx pgx.Tx) (string, error) {
		var created bool
		err := tx.QueryRow(ctx, `
			WITH ins AS (INSERT INTO workspaces (owner_user_id, slug) VALUES ($1::uuid, $2)
			             ON CONFLICT (owner_user_id, slug) WHERE owner_user_id IS NOT NULL DO NOTHING RETURNING id)
			SELECT id::text, true FROM ins
			UNION ALL SELECT id::text, false FROM workspaces WHERE owner_user_id = $1::uuid AND slug = $2
			LIMIT 1`, userID, slug).Scan(&id, &created)
		if isCheckViolation(err) {
			return "", invalid("workspace names use lowercase letters, digits, '.', '_' and '-'",
				field("workspace", "malformed"))
		}
		if err != nil || !created {
			return "", err
		}
		return userID, nil
	})
	if err != nil {
		return "", err
	}
	s.cache.evict(userID)
	return id, nil
}

// scopeSet is a set of scopes, expressed by owner ids rather than scope ids
// so a scope needn't exist yet to be readable.
type scopeSet struct {
	orgs []string // kind org
	user string   // owner of the personal layers below
	// userGlobal includes the user's global layer (kind user).
	userGlobal bool
	// shared is every org and workspace layer; operator use only.
	shared bool
	ws     []string // kind workspace
	uws    []string // kind user_workspace (with user)
}

// where renders the predicate on scopes alias s, appending its arguments.
func (ss scopeSet) where(args *[]any) string {
	add := func(v any) string { *args = append(*args, v); return "$" + strconv.Itoa(len(*args)) }
	var parts []string
	if ss.shared {
		parts = append(parts, "(s.kind IN ('org', 'workspace'))")
	}
	if len(ss.orgs) > 0 {
		parts = append(parts, "(s.kind = 'org' AND s.org_id = ANY("+add(ss.orgs)+"::uuid[]))")
	}
	if len(ss.ws) > 0 {
		parts = append(parts, "(s.kind = 'workspace' AND s.workspace_id = ANY("+add(ss.ws)+"::uuid[]))")
	}
	if ss.user != "" && (ss.userGlobal || len(ss.uws) > 0) {
		u := add(ss.user)
		if ss.userGlobal {
			parts = append(parts, "(s.kind = 'user' AND s.user_id = "+u+"::uuid)")
		}
		if len(ss.uws) > 0 {
			parts = append(parts, "(s.kind = 'user_workspace' AND s.user_id = "+u+
				"::uuid AND s.workspace_id = ANY("+add(ss.uws)+"::uuid[]))")
		}
	}
	if len(parts) == 0 {
		return "FALSE"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// readable returns what the caller may read in a workspace context (nil =
// no workspace: org + personal global layers only).
func (s *Store) readable(ctx context.Context, p *Principal, w *wsContext) (scopeSet, error) {
	if !p.isUser() {
		ss := scopeSet{orgs: []string{p.OrgID}}
		if p.WorkspaceID != "" {
			ss.ws = []string{p.WorkspaceID}
		}
		return ss, nil
	}
	mb, err := s.membership(ctx, p.UserID)
	if err != nil {
		return scopeSet{}, err
	}
	ss := scopeSet{user: p.UserID, userGlobal: true}
	switch {
	case w == nil || w.personal:
		for id := range mb.orgs {
			ss.orgs = append(ss.orgs, id)
		}
		if w != nil && w.id != "" {
			ss.uws = []string{w.id}
		}
	default:
		ss.orgs = []string{w.orgID}
		ss.ws = []string{w.id}
		ss.uws = []string{w.id}
	}
	return ss, nil
}

// reachable is everything the caller could read in any context; used for
// get/update/delete by id, which must not depend on the context.
func (s *Store) reachable(ctx context.Context, p *Principal, forWrite bool) (scopeSet, error) {
	if !p.isUser() {
		if p.WorkspaceID != "" { // a pinned key works at workspace level
			if forWrite {
				return scopeSet{ws: []string{p.WorkspaceID}}, nil
			}
			return scopeSet{orgs: []string{p.OrgID}, ws: []string{p.WorkspaceID}}, nil
		}
		return scopeSet{orgs: []string{p.OrgID}}, nil
	}
	mb, err := s.membership(ctx, p.UserID)
	if err != nil {
		return scopeSet{}, err
	}
	ss := scopeSet{user: p.UserID, userGlobal: true}
	for id, o := range mb.orgs {
		if !forWrite || o.role == "owner" || o.role == "admin" {
			ss.orgs = append(ss.orgs, id)
		}
	}
	for id, w := range mb.ws {
		ss.uws = append(ss.uws, id) // own personal layer in any reachable workspace
		if !w.personal && (!forWrite || w.role == "writer") {
			ss.ws = append(ss.ws, id)
		}
	}
	return ss, nil
}

// target is a concrete scope to write a new memory into.
type target struct {
	kind                string
	orgID, wsID, userID any // nil or uuid string
}

func needsWorkspace(layer string) apperr.Details {
	return apperr.Details{"field": "workspace", "reason": "required", "layer": layer}
}

// writeTarget resolves the scope a new memory goes to and checks the caller
// may write there. There is deliberately no default layer.
func (s *Store) writeTarget(ctx context.Context, p *Principal, layer string, w *wsContext, orgSlug string) (
	*target, error) {
	switch layer {
	case LayerUser:
		if !p.isUser() {
			return nil, forbidden("org keys have no personal layer", reason("org_key"))
		}
		return &target{kind: "user", userID: p.UserID}, nil

	case LayerUserWorkspace:
		if !p.isUser() {
			return nil, forbidden("org keys have no personal layer", reason("org_key"))
		}
		if w == nil {
			return nil, invalid("layer user@workspace needs a workspace", needsWorkspace(layer))
		}
		return &target{kind: "user_workspace", userID: p.UserID, wsID: w.id}, nil

	case LayerWorkspace:
		if w == nil {
			return nil, invalid("layer workspace needs a workspace", needsWorkspace(layer))
		}
		if w.personal {
			return nil, invalid("personal workspaces have no shared layer; use user@workspace",
				field("layer", "personal_workspace"))
		}
		if w.role != "writer" {
			return nil, forbidden("read-only member of "+w.path,
				apperr.Details{"reason": "read_only", "workspace": w.path})
		}
		return &target{kind: "workspace", orgID: w.orgID, wsID: w.id}, nil

	case LayerOrg:
		return s.orgTarget(ctx, p, w, orgSlug)

	case "":
		return nil, invalid("layer is required: one of org, user, workspace, user@workspace",
			field("layer", "required"))
	}
	return nil, invalid("layer must be one of org, user, workspace, user@workspace",
		apperr.Details{"field": "layer", "reason": "unknown", "value": layer})
}

// writableLayers lists, lowest first, the layers writeTarget accepts from w.
// Outside an org workspace a user names the org to write its layer, so org
// counts when the user administers any.
func (s *Store) writableLayers(ctx context.Context, p *Principal, w *wsContext) ([]string, error) {
	org := ""
	if p.isUser() && (w == nil || w.personal) {
		mb, err := s.membership(ctx, p.UserID)
		if err != nil {
			return nil, err
		}
		for _, o := range mb.orgs {
			if o.role == "owner" || o.role == "admin" {
				org = o.slug
			}
		}
	}
	layers := []string{}
	for _, layer := range []string{LayerOrg, LayerUser, LayerWorkspace, LayerUserWorkspace} {
		_, err := s.writeTarget(ctx, p, layer, w, org)
		if _, refused := errors.AsType[*apperr.Error](err); refused {
			continue
		}
		if err != nil {
			return nil, err
		}
		layers = append(layers, layer)
	}
	return layers, nil
}

func (s *Store) orgTarget(ctx context.Context, p *Principal, w *wsContext, orgSlug string) (*target, error) {
	if !p.isUser() {
		if p.WorkspaceID != "" {
			return nil, forbidden("a workspace-pinned key cannot write the org layer", reason("pinned_key"))
		}
		return &target{kind: "org", orgID: p.OrgID}, nil
	}
	mb, err := s.membership(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	orgID := ""
	switch {
	case w != nil && !w.personal:
		orgID = w.orgID
	case orgSlug != "":
		for id, o := range mb.orgs {
			if o.slug == strings.ToLower(orgSlug) {
				orgID = id
			}
		}
	case len(mb.orgs) == 1:
		for id := range mb.orgs {
			orgID = id
		}
	}
	if orgID == "" {
		return nil, invalid("layer org needs an org workspace context or an org you belong to",
			field("org", "required"))
	}
	if r := mb.orgs[orgID].role; r != "owner" && r != "admin" {
		return nil, forbidden("only org owners and admins can write the org layer", reason("not_admin"))
	}
	return &target{kind: "org", orgID: orgID}, nil
}
