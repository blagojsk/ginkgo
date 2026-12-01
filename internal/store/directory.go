package store

// Directory: orgs, users, memberships and workspaces. Used by the CLI and
// the operator UI. Every change invalidates the access cache.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrConflict = errors.New("already exists")

type Org struct {
	ID         string    `json:"id"`
	Slug       string    `json:"slug"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	Members    int64     `json:"members"`
	Workspaces int64     `json:"workspaces"`
}

type User struct {
	ID        string    `json:"id"`
	Handle    string    `json:"handle"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Orgs      []string  `json:"orgs"`
	// Counts only: operators never see personal memory content (decision B1).
	UserMemories          int64 `json:"user_memories"`
	UserWorkspaceMemories int64 `json:"user_workspace_memories"`
}

type Member struct {
	UserID string `json:"user_id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Role   string `json:"role"`
}

type Workspace struct {
	ID      string   `json:"id"`
	Path    string   `json:"path"`
	Slug    string   `json:"slug"`
	Name    string   `json:"name"`
	Members []Member `json:"members"`
}

type OrgDetail struct {
	Org
	People     []Member    `json:"people"`
	Spaces     []Workspace `json:"workspace_list"`
	OrgMemCnt  int64       `json:"org_memories"`
	WorkMemCnt int64       `json:"workspace_memories"`
}

func slugOK(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' && i > 0) {
			return false
		}
	}
	return true
}

func dirErr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case isUniqueViolation(err):
		return conflictError(what + " already exists")
	case isCheckViolation(err):
		return invalid("invalid " + what + " name: use lowercase letters, digits and '-'")
	case errors.Is(err, pgx.ErrNoRows):
		return invalid(what + " not found")
	}
	return err
}

type conflictError string

func (e conflictError) Error() string { return string(e) }
func (e conflictError) Unwrap() error { return ErrConflict }

func (s *Store) CreateOrg(ctx context.Context, slug, name string) (*Org, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !slugOK(slug) {
		return nil, invalid("org slug: lowercase letters, digits and '-', up to 63 characters")
	}
	var o Org
	err := s.pool.QueryRow(ctx, `INSERT INTO orgs (slug, name) VALUES ($1, $2) RETURNING id::text, slug, name, created_at`,
		slug, strings.TrimSpace(name)).Scan(&o.ID, &o.Slug, &o.Name, &o.CreatedAt)
	return &o, dirErr(err, "org")
}

func (s *Store) CreateUser(ctx context.Context, handle, name string) (*User, error) {
	handle = strings.ToLower(strings.TrimSpace(handle))
	if !slugOK(handle) {
		return nil, invalid("user handle: lowercase letters, digits and '-', up to 63 characters")
	}
	u := User{Orgs: []string{}}
	err := s.pool.QueryRow(ctx, `INSERT INTO users (handle, name) VALUES ($1, $2) RETURNING id::text, handle, name, created_at`,
		handle, strings.TrimSpace(name)).Scan(&u.ID, &u.Handle, &u.Name, &u.CreatedAt)
	return &u, dirErr(err, "user")
}

func (s *Store) ListOrgs(ctx context.Context) ([]Org, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT o.id::text, o.slug, o.name, o.created_at,
		       (SELECT count(*) FROM org_members m WHERE m.org_id = o.id),
		       (SELECT count(*) FROM workspaces w WHERE w.org_id = o.id)
		FROM orgs o ORDER BY o.slug`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Org, error) {
		var o Org
		return o, r.Scan(&o.ID, &o.Slug, &o.Name, &o.CreatedAt, &o.Members, &o.Workspaces)
	})
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.id::text, u.handle, u.name, u.created_at,
		       coalesce((SELECT array_agg(o.slug ORDER BY o.slug) FROM org_members m JOIN orgs o ON o.id = m.org_id WHERE m.user_id = u.id), '{}'),
		       (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id WHERE s.kind = 'user' AND s.user_id = u.id),
		       (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id WHERE s.kind = 'user_workspace' AND s.user_id = u.id)
		FROM users u ORDER BY u.handle`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) {
		var u User
		return u, r.Scan(&u.ID, &u.Handle, &u.Name, &u.CreatedAt, &u.Orgs, &u.UserMemories, &u.UserWorkspaceMemories)
	})
}

func (s *Store) GetOrg(ctx context.Context, slug string) (*OrgDetail, error) {
	var d OrgDetail
	err := s.pool.QueryRow(ctx, `
		SELECT o.id::text, o.slug, o.name, o.created_at,
		  (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id WHERE s.kind = 'org' AND s.org_id = o.id),
		  (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id WHERE s.kind = 'workspace' AND s.org_id = o.id)
		FROM orgs o WHERE o.slug = $1`, slug).Scan(&d.ID, &d.Slug, &d.Name, &d.CreatedAt, &d.OrgMemCnt, &d.WorkMemCnt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT u.id::text, u.handle, u.name, m.role FROM org_members m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = $1::uuid ORDER BY u.handle`, d.ID)
	if err != nil {
		return nil, err
	}
	d.People, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Member, error) {
		var m Member
		return m, r.Scan(&m.UserID, &m.Handle, &m.Name, &m.Role)
	})
	if err != nil {
		return nil, err
	}
	d.Members = int64(len(d.People))

	rows, err = s.pool.Query(ctx, `
		SELECT w.id::text, w.slug, w.name, u.id::text, u.handle, u.name, wm.role
		FROM workspaces w
		LEFT JOIN workspace_members wm ON wm.workspace_id = w.id
		LEFT JOIN users u ON u.id = wm.user_id
		WHERE w.org_id = $1::uuid ORDER BY w.slug, u.handle`, d.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d.Spaces = []Workspace{}
	for rows.Next() {
		var id, wslug, wname string
		var uid, handle, uname, role *string
		if err := rows.Scan(&id, &wslug, &wname, &uid, &handle, &uname, &role); err != nil {
			return nil, err
		}
		if n := len(d.Spaces); n == 0 || d.Spaces[n-1].ID != id {
			d.Spaces = append(d.Spaces, Workspace{ID: id, Slug: wslug, Name: wname, Path: d.Slug + "/" + wslug, Members: []Member{}})
		}
		if uid != nil {
			ws := &d.Spaces[len(d.Spaces)-1]
			ws.Members = append(ws.Members, Member{UserID: *uid, Handle: *handle, Name: *uname, Role: *role})
		}
	}
	d.Workspaces = int64(len(d.Spaces))
	return &d, rows.Err()
}

func (s *Store) SetOrgMember(ctx context.Context, org, handle, role string) error {
	if role == "" {
		role = "member"
	}
	if role != "owner" && role != "admin" && role != "member" {
		return invalid("org role must be owner, admin or member")
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO org_members (org_id, user_id, role)
		SELECT o.id, u.id, $3 FROM orgs o, users u WHERE o.slug = $1 AND u.handle = $2
		ON CONFLICT (org_id, user_id) DO UPDATE SET role = EXCLUDED.role`, org, handle, role)
	if err == nil && tag.RowsAffected() == 0 {
		return invalid("no such org or user")
	}
	s.InvalidateAccess()
	return err
}

// RemoveOrgMember also removes the user from the org's workspaces. Their
// personal memories in those workspaces stay theirs but become unreachable.
func (s *Store) RemoveOrgMember(ctx context.Context, org, handle string) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			DELETE FROM workspace_members wm USING workspaces w, orgs o, users u
			WHERE wm.workspace_id = w.id AND w.org_id = o.id AND o.slug = $1 AND wm.user_id = u.id AND u.handle = $2`, org, handle); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			DELETE FROM org_members m USING orgs o, users u
			WHERE m.org_id = o.id AND o.slug = $1 AND m.user_id = u.id AND u.handle = $2`, org, handle)
		if err == nil && tag.RowsAffected() == 0 {
			return invalid("not a member")
		}
		return err
	})
	s.InvalidateAccess()
	return err
}

func splitPath(path string) (org, slug string, err error) {
	org, slug, ok := strings.Cut(strings.ToLower(strings.TrimSpace(path)), "/")
	if !ok || org == "" || slug == "" || org == "~" {
		return "", "", invalid("org workspace must look like 'org/workspace'")
	}
	return org, slug, nil
}

func (s *Store) CreateWorkspace(ctx context.Context, path, name string) (*Workspace, error) {
	org, slug, err := splitPath(path)
	if err != nil {
		return nil, err
	}
	w := Workspace{Path: org + "/" + slug, Slug: slug, Name: strings.TrimSpace(name), Members: []Member{}}
	err = s.pool.QueryRow(ctx, `INSERT INTO workspaces (org_id, slug, name) SELECT id, $2, $3 FROM orgs WHERE slug = $1 RETURNING id::text`,
		org, slug, w.Name).Scan(&w.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalid("no such org")
	}
	return &w, dirErr(err, "workspace")
}

// SetWorkspaceMember adds an org member to an org workspace.
func (s *Store) SetWorkspaceMember(ctx context.Context, path, handle, role string) error {
	if role == "" {
		role = "writer"
	}
	if role != "writer" && role != "reader" {
		return invalid("workspace role must be writer or reader")
	}
	org, slug, err := splitPath(path)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO workspace_members (workspace_id, user_id, role)
		SELECT w.id, u.id, $4 FROM workspaces w
		JOIN orgs o ON o.id = w.org_id
		JOIN users u ON u.handle = $3
		JOIN org_members m ON m.org_id = o.id AND m.user_id = u.id
		WHERE o.slug = $1 AND w.slug = $2
		ON CONFLICT (workspace_id, user_id) DO UPDATE SET role = EXCLUDED.role`, org, slug, handle, role)
	if err == nil && tag.RowsAffected() == 0 {
		return invalid("no such workspace, or the user is not a member of the org")
	}
	s.InvalidateAccess()
	return err
}

func (s *Store) RemoveWorkspaceMember(ctx context.Context, path, handle string) error {
	org, slug, err := splitPath(path)
	if err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM workspace_members wm USING workspaces w, orgs o, users u
		WHERE wm.workspace_id = w.id AND w.org_id = o.id AND o.slug = $1 AND w.slug = $2
		  AND wm.user_id = u.id AND u.handle = $3`, org, slug, handle)
	if err == nil && tag.RowsAffected() == 0 {
		return invalid("not a member")
	}
	s.InvalidateAccess()
	return err
}

// MeInfo describes a principal and what it can reach, for GET /v1/me.
type MeInfo struct {
	*Principal
	Orgs       map[string]string `json:"orgs,omitempty"`       // slug → role
	Workspaces map[string]string `json:"workspaces,omitempty"` // path → role
}

func (s *Store) Me(ctx context.Context, p *Principal) (*MeInfo, error) {
	me := &MeInfo{Principal: p}
	if !p.isUser() {
		return me, nil
	}
	mb, err := s.membership(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	me.Orgs, me.Workspaces = map[string]string{}, map[string]string{}
	for _, o := range mb.orgs {
		me.Orgs[o.slug] = o.role
	}
	for _, w := range mb.ws {
		me.Workspaces[w.path()] = w.role
	}
	return me, nil
}
