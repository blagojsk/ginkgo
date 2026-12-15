package store

// Directory: orgs, users, memberships and workspaces. Used by the CLI and
// the operator UI. Every membership change is announced, so every process
// drops the member's cached access at once.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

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
	Operator  bool      `json:"operator"`
	// SignIns are the linked accounts, as "provider:email-or-login".
	SignIns []string `json:"sign_ins"`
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

// dirErr reports a constraint violation on a new org, user or workspace.
func dirErr(err error, what string) error {
	switch {
	case isUniqueViolation(err):
		return apperr.New(apperr.Conflict, what+" already exists", apperr.Details{"resource": what})
	case isCheckViolation(err):
		return invalid("invalid "+what+" name: use lowercase letters, digits and '-'", field(what, "malformed"))
	}
	return err
}

func (s *Store) CreateOrg(ctx context.Context, slug, name string) (*Org, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !slugOK(slug) {
		return nil, invalid("org slug: lowercase letters, digits and '-', up to 63 characters",
			field("slug", "malformed"))
	}
	o := Org{Slug: slug, Name: strings.TrimSpace(name)}
	err := s.pool.QueryRow(ctx, `INSERT INTO orgs (slug, name) VALUES ($1, $2) RETURNING id::text, created_at`,
		o.Slug, o.Name).Scan(&o.ID, &o.CreatedAt)
	if err != nil {
		return nil, dirErr(err, "org")
	}
	return &o, nil
}

func (s *Store) CreateUser(ctx context.Context, handle, name string) (*User, error) {
	handle = strings.ToLower(strings.TrimSpace(handle))
	if !slugOK(handle) {
		return nil, invalid("user handle: lowercase letters, digits and '-', up to 63 characters",
			field("handle", "malformed"))
	}
	u := User{Handle: handle, Name: strings.TrimSpace(name), Orgs: []string{}, SignIns: []string{}}
	err := s.pool.QueryRow(ctx, `INSERT INTO users (handle, name) VALUES ($1, $2) RETURNING id::text, created_at`,
		u.Handle, u.Name).Scan(&u.ID, &u.CreatedAt)
	if err != nil {
		return nil, dirErr(err, "user")
	}
	return &u, nil
}

func (s *Store) ListOrgs(ctx context.Context) ([]Org, error) {
	return collect(ctx, s.pool, func(r pgx.CollectableRow) (Org, error) {
		var o Org
		return o, r.Scan(&o.ID, &o.Slug, &o.Name, &o.CreatedAt, &o.Members, &o.Workspaces)
	}, `
		SELECT o.id::text, o.slug, o.name, o.created_at,
		       (SELECT count(*) FROM org_members m WHERE m.org_id = o.id),
		       (SELECT count(*) FROM workspaces w WHERE w.org_id = o.id)
		FROM orgs o ORDER BY o.slug`)
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	return collect(ctx, s.pool, func(r pgx.CollectableRow) (User, error) {
		var u User
		return u, r.Scan(&u.ID, &u.Handle, &u.Name, &u.CreatedAt, &u.Orgs, &u.Operator, &u.SignIns,
			&u.UserMemories, &u.UserWorkspaceMemories)
	}, `
		SELECT u.id::text, u.handle, u.name, u.created_at,
		       coalesce((SELECT array_agg(o.slug ORDER BY o.slug)
		                 FROM org_members m JOIN orgs o ON o.id = m.org_id WHERE m.user_id = u.id), '{}'),
		       u.operator,
		       coalesce((SELECT array_agg(i.provider || ':' || i.hint ORDER BY i.provider)
		                 FROM user_identities i WHERE i.user_id = u.id), '{}'),
		       (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id
		        WHERE s.kind = 'user' AND s.user_id = u.id),
		       (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id
		        WHERE s.kind = 'user_workspace' AND s.user_id = u.id)
		FROM users u ORDER BY u.handle`)
}

func (s *Store) GetOrg(ctx context.Context, slug string) (*OrgDetail, error) {
	var d OrgDetail
	err := s.pool.QueryRow(ctx, `
		SELECT o.id::text, o.slug, o.name, o.created_at,
		  (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id WHERE s.kind = 'org' AND s.org_id = o.id),
		  (SELECT count(*) FROM memories x JOIN scopes s ON s.id = x.scope_id
		   WHERE s.kind = 'workspace' AND s.org_id = o.id)
		FROM orgs o WHERE o.slug = $1`, slug).Scan(&d.ID, &d.Slug, &d.Name, &d.CreatedAt, &d.OrgMemCnt, &d.WorkMemCnt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound("org")
	}
	if err != nil {
		return nil, err
	}
	d.People, err = collect(ctx, s.pool, func(r pgx.CollectableRow) (Member, error) {
		var m Member
		return m, r.Scan(&m.UserID, &m.Handle, &m.Name, &m.Role)
	}, `
		SELECT u.id::text, u.handle, u.name, m.role FROM org_members m JOIN users u ON u.id = m.user_id
		WHERE m.org_id = $1::uuid ORDER BY u.handle`, d.ID)
	if err != nil {
		return nil, err
	}
	d.Members = int64(len(d.People))

	type row struct {
		ws     Workspace
		member *Member
	}
	rows, err := collect(ctx, s.pool, func(r pgx.CollectableRow) (row, error) {
		var x row
		var uid, handle, uname, role *string
		err := r.Scan(&x.ws.ID, &x.ws.Slug, &x.ws.Name, &uid, &handle, &uname, &role)
		if uid != nil {
			x.member = &Member{UserID: *uid, Handle: *handle, Name: *uname, Role: *role}
		}
		return x, err
	}, `
		SELECT w.id::text, w.slug, w.name, u.id::text, u.handle, u.name, wm.role
		FROM workspaces w
		LEFT JOIN workspace_members wm ON wm.workspace_id = w.id
		LEFT JOIN users u ON u.id = wm.user_id
		WHERE w.org_id = $1::uuid ORDER BY w.slug, u.handle`, d.ID)
	if err != nil {
		return nil, err
	}
	d.Spaces = []Workspace{}
	for _, x := range rows {
		if n := len(d.Spaces); n == 0 || d.Spaces[n-1].ID != x.ws.ID {
			x.ws.Path, x.ws.Members = d.Slug+"/"+x.ws.Slug, []Member{}
			d.Spaces = append(d.Spaces, x.ws)
		}
		if x.member != nil {
			ws := &d.Spaces[len(d.Spaces)-1]
			ws.Members = append(ws.Members, *x.member)
		}
	}
	d.Workspaces = int64(len(d.Spaces))
	return &d, nil
}

func (s *Store) SetOrgMember(ctx context.Context, org, handle, role string) error {
	if role == "" {
		role = "member"
	}
	if role != "owner" && role != "admin" && role != "member" {
		return invalid("org role must be owner, admin or member", field("role", "unknown"))
	}
	return s.changeAccess(ctx, func(tx pgx.Tx) (string, error) {
		return memberChanged(tx.QueryRow(ctx, `
			INSERT INTO org_members (org_id, user_id, role)
			SELECT o.id, u.id, $3 FROM orgs o, users u WHERE o.slug = $1 AND u.handle = $2
			ON CONFLICT (org_id, user_id) DO UPDATE SET role = EXCLUDED.role
			RETURNING user_id::text`, org, handle, role), invalid("no such org or user", reason("not_found")))
	})
}

// memberChanged scans the id of the member a write changed, or returns none
// when it changed nothing.
func memberChanged(row pgx.Row, none error) (string, error) {
	var userID string
	err := row.Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", none
	}
	return userID, err
}

// RemoveOrgMember also removes the user from the org's workspaces. Their
// personal memories in those workspaces stay theirs but become unreachable.
func (s *Store) RemoveOrgMember(ctx context.Context, org, handle string) error {
	return s.changeAccess(ctx, func(tx pgx.Tx) (string, error) {
		if _, err := tx.Exec(ctx, `
			DELETE FROM workspace_members wm USING workspaces w, orgs o, users u
			WHERE wm.workspace_id = w.id AND w.org_id = o.id AND o.slug = $1
			  AND wm.user_id = u.id AND u.handle = $2`, org, handle); err != nil {
			return "", err
		}
		return memberChanged(tx.QueryRow(ctx, `
			DELETE FROM org_members m USING orgs o, users u
			WHERE m.org_id = o.id AND o.slug = $1 AND m.user_id = u.id AND u.handle = $2
			RETURNING m.user_id::text`, org, handle), invalid("not a member", reason("not_member")))
	})
}

func splitPath(path string) (org, slug string, err error) {
	org, slug, ok := strings.Cut(strings.ToLower(strings.TrimSpace(path)), "/")
	if !ok || org == "" || slug == "" || org == "~" {
		return "", "", invalid("org workspace must look like 'org/workspace'", field("workspace", "malformed"))
	}
	return org, slug, nil
}

func (s *Store) CreateWorkspace(ctx context.Context, path, name string) (*Workspace, error) {
	org, slug, err := splitPath(path)
	if err != nil {
		return nil, err
	}
	w := Workspace{Path: org + "/" + slug, Slug: slug, Name: strings.TrimSpace(name), Members: []Member{}}
	err = s.pool.QueryRow(ctx, `INSERT INTO workspaces (org_id, slug, name) SELECT id, $2, $3 FROM orgs WHERE slug = $1
		RETURNING id::text`, org, slug, w.Name).Scan(&w.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, invalid("no such org", field("org", "not_found"))
	}
	if err != nil {
		return nil, dirErr(err, "workspace")
	}
	return &w, nil
}

// SetWorkspaceMember adds an org member to an org workspace.
func (s *Store) SetWorkspaceMember(ctx context.Context, path, handle, role string) error {
	if role == "" {
		role = "writer"
	}
	if role != "writer" && role != "reader" {
		return invalid("workspace role must be writer or reader", field("role", "unknown"))
	}
	org, slug, err := splitPath(path)
	if err != nil {
		return err
	}
	return s.changeAccess(ctx, func(tx pgx.Tx) (string, error) {
		return memberChanged(tx.QueryRow(ctx, `
			INSERT INTO workspace_members (workspace_id, user_id, role)
			SELECT w.id, u.id, $4 FROM workspaces w
			JOIN orgs o ON o.id = w.org_id
			JOIN users u ON u.handle = $3
			JOIN org_members m ON m.org_id = o.id AND m.user_id = u.id
			WHERE o.slug = $1 AND w.slug = $2
			ON CONFLICT (workspace_id, user_id) DO UPDATE SET role = EXCLUDED.role
			RETURNING user_id::text`, org, slug, handle, role),
			invalid("no such workspace, or the user is not a member of the org", reason("not_found")))
	})
}

func (s *Store) RemoveWorkspaceMember(ctx context.Context, path, handle string) error {
	org, slug, err := splitPath(path)
	if err != nil {
		return err
	}
	return s.changeAccess(ctx, func(tx pgx.Tx) (string, error) {
		return memberChanged(tx.QueryRow(ctx, `
			DELETE FROM workspace_members wm USING workspaces w, orgs o, users u
			WHERE wm.workspace_id = w.id AND w.org_id = o.id AND o.slug = $1 AND w.slug = $2
			  AND wm.user_id = u.id AND u.handle = $3
			RETURNING wm.user_id::text`, org, slug, handle), invalid("not a member", reason("not_member")))
	})
}
