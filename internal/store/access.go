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
	"sync"
	"time"
)

var ErrForbidden = errors.New("forbidden")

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

// Principal is the authenticated caller: a user key, or an org key that may
// be pinned to one org workspace.
type Principal struct {
	KeyID       string `json:"key_id"`
	KeyName     string `json:"key_name"`
	UserID      string `json:"user_id,omitempty"`
	Handle      string `json:"user,omitempty"`
	OrgID       string `json:"org_id,omitempty"`
	OrgSlug     string `json:"org,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"` // org key pinned to a workspace
	Workspace   string `json:"workspace,omitempty"`
}

func (p *Principal) isUser() bool { return p.UserID != "" }

type orgMember struct{ slug, role string }

type wsMember struct {
	id, orgID, orgSlug, slug, role string
	personal                       bool
}

func (w wsMember) path() string {
	if w.personal {
		return "~/" + w.slug
	}
	return w.orgSlug + "/" + w.slug
}

// membership is a cached snapshot of what a user belongs to.
type membership struct {
	orgs    map[string]orgMember // org id → role
	ws      map[string]wsMember  // workspace id → membership (personal ones included)
	byPath  map[string]wsMember
	expires time.Time
}

type accessCache struct {
	mu sync.Mutex
	m  map[string]*membership
}

const membershipTTL = 30 * time.Second

// InvalidateAccess drops cached memberships; directory changes call it so
// they take effect at once in this process (other processes within the TTL).
func (s *Store) InvalidateAccess() {
	s.cache.mu.Lock()
	clear(s.cache.m)
	s.cache.mu.Unlock()
}

func (s *Store) membership(ctx context.Context, userID string) (*membership, error) {
	s.cache.mu.Lock()
	mb := s.cache.m[userID]
	s.cache.mu.Unlock()
	if mb != nil && time.Now().Before(mb.expires) {
		return mb, nil
	}

	mb = &membership{orgs: map[string]orgMember{}, ws: map[string]wsMember{}, byPath: map[string]wsMember{}, expires: time.Now().Add(membershipTTL)}
	rows, err := s.pool.Query(ctx, `
		SELECT o.id::text, o.slug, m.role FROM org_members m JOIN orgs o ON o.id = m.org_id WHERE m.user_id = $1::uuid`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var om orgMember
		if err := rows.Scan(&id, &om.slug, &om.role); err != nil {
			rows.Close()
			return nil, err
		}
		mb.orgs[id] = om
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Org workspaces count only while the user is still in the org.
	rows, err = s.pool.Query(ctx, `
		SELECT w.id::text, o.id::text, o.slug, w.slug, wm.role, false
		FROM workspace_members wm
		JOIN workspaces w ON w.id = wm.workspace_id
		JOIN orgs o ON o.id = w.org_id
		JOIN org_members om ON om.org_id = o.id AND om.user_id = wm.user_id
		WHERE wm.user_id = $1::uuid
		UNION ALL
		SELECT w.id::text, '', '', w.slug, 'writer', true FROM workspaces w WHERE w.owner_user_id = $1::uuid`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var w wsMember
		if err := rows.Scan(&w.id, &w.orgID, &w.orgSlug, &w.slug, &w.role, &w.personal); err != nil {
			return nil, err
		}
		mb.ws[w.id] = w
		mb.byPath[w.path()] = w
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.cache.mu.Lock()
	s.cache.m[userID] = mb
	s.cache.mu.Unlock()
	return mb, nil
}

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
		return "", invalid("workspace must look like 'org/workspace', or '~/name' for a personal one")
	}
	return ref, nil
}

func (s *Store) invalidateUser(userID string) {
	s.cache.mu.Lock()
	delete(s.cache.m, userID)
	s.cache.mu.Unlock()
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
		return nil, forbidden("this org key can only use its pinned workspace as context")
	}
	mb, err := s.membership(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	if w, ok := mb.byPath[path]; ok {
		return &wsContext{id: w.id, orgID: w.orgID, path: path, personal: w.personal, role: w.role}, nil
	}
	if !strings.HasPrefix(path, "~/") {
		return nil, forbidden("not a member of workspace " + path)
	}
	if !create {
		return &wsContext{path: path, personal: true, role: "writer"}, nil
	}
	slug := strings.TrimPrefix(path, "~/")
	var id string
	err = s.pool.QueryRow(ctx, `
		WITH ins AS (INSERT INTO workspaces (owner_user_id, slug) VALUES ($1::uuid, $2)
		             ON CONFLICT (owner_user_id, slug) WHERE owner_user_id IS NOT NULL DO NOTHING RETURNING id)
		SELECT id::text FROM ins
		UNION ALL SELECT id::text FROM workspaces WHERE owner_user_id = $1::uuid AND slug = $2
		LIMIT 1`, p.UserID, slug).Scan(&id)
	if err != nil {
		if isCheckViolation(err) {
			return nil, invalid("workspace names use lowercase letters, digits, '.', '_' and '-'")
		}
		return nil, err
	}
	s.invalidateUser(p.UserID)
	return &wsContext{id: id, path: path, personal: true, role: "writer"}, nil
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
			parts = append(parts, "(s.kind = 'user_workspace' AND s.user_id = "+u+"::uuid AND s.workspace_id = ANY("+add(ss.uws)+"::uuid[]))")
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
	kind                  string
	orgID, wsID, userID   any // nil or uuid string
	layer, path, orgCheck string
}

// writeTarget resolves the scope a new memory goes to and checks the caller
// may write there. There is deliberately no default layer.
func (s *Store) writeTarget(ctx context.Context, p *Principal, layer string, w *wsContext, orgSlug string) (*target, error) {
	switch layer {
	case LayerUser:
		if !p.isUser() {
			return nil, forbidden("org keys have no personal layer")
		}
		return &target{kind: "user", userID: p.UserID}, nil

	case LayerUserWorkspace:
		if !p.isUser() {
			return nil, forbidden("org keys have no personal layer")
		}
		if w == nil {
			return nil, invalid("layer user@workspace needs a workspace")
		}
		return &target{kind: "user_workspace", userID: p.UserID, wsID: w.id}, nil

	case LayerWorkspace:
		if w == nil {
			return nil, invalid("layer workspace needs a workspace")
		}
		if w.personal {
			return nil, invalid("personal workspaces have no shared layer; use user@workspace")
		}
		if w.role != "writer" {
			return nil, forbidden("read-only member of " + w.path)
		}
		return &target{kind: "workspace", orgID: w.orgID, wsID: w.id}, nil

	case LayerOrg:
		if !p.isUser() {
			if p.WorkspaceID != "" {
				return nil, forbidden("a workspace-pinned key cannot write the org layer")
			}
			return &target{kind: "org", orgID: p.OrgID}, nil
		}
		mb, err := s.membership(ctx, p.UserID)
		if err != nil {
			return nil, err
		}
		orgID := ""
		if w != nil && !w.personal {
			orgID = w.orgID
		} else if orgSlug != "" {
			for id, o := range mb.orgs {
				if o.slug == strings.ToLower(orgSlug) {
					orgID = id
				}
			}
		} else if len(mb.orgs) == 1 {
			for id := range mb.orgs {
				orgID = id
			}
		}
		if orgID == "" {
			return nil, invalid("layer org needs an org workspace context or an org you belong to")
		}
		if r := mb.orgs[orgID].role; r != "owner" && r != "admin" {
			return nil, forbidden("only org owners and admins can write the org layer")
		}
		return &target{kind: "org", orgID: orgID}, nil
	}
	return nil, invalid("layer must be one of org, user, workspace, user@workspace")
}

type forbiddenError string

func (e forbiddenError) Error() string { return string(e) }
func (e forbiddenError) Unwrap() error { return ErrForbidden }

func forbidden(msg string) error { return forbiddenError(msg) }
