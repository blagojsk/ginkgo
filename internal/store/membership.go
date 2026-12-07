package store

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// MembershipTTL bounds how stale a cached membership can get when a change
// made elsewhere is not announced to this process.
const MembershipTTL = 30 * time.Second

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
	orgs    map[string]orgMember // org id → membership
	ws      map[string]wsMember  // workspace id → membership (personal ones included)
	byPath  map[string]wsMember
	expires time.Time
}

type accessCache struct {
	mu  sync.Mutex
	m   map[string]*membership
	now func() time.Time
}

func (c *accessCache) get(userID string) *membership {
	c.mu.Lock()
	defer c.mu.Unlock()
	if mb := c.m[userID]; mb != nil && c.now().Before(mb.expires) {
		return mb
	}
	return nil
}

func (c *accessCache) put(userID string, mb *membership) {
	c.mu.Lock()
	c.m[userID] = mb
	c.mu.Unlock()
}

func (c *accessCache) evict(userID string) {
	c.mu.Lock()
	delete(c.m, userID)
	c.mu.Unlock()
}

// InvalidateAccess drops every cached membership.
func (s *Store) InvalidateAccess() {
	s.cache.mu.Lock()
	clear(s.cache.m)
	s.cache.mu.Unlock()
}

func (s *Store) membership(ctx context.Context, userID string) (*membership, error) {
	if mb := s.cache.get(userID); mb != nil {
		return mb, nil
	}
	type row struct {
		kind string
		wsMember
	}
	// Org workspaces count only while the user is still in the org.
	rs, err := collect(ctx, s.pool, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.kind, &x.id, &x.orgID, &x.orgSlug, &x.slug, &x.role, &x.personal)
	}, `
		SELECT 'org', o.id::text, o.id::text, o.slug, '', m.role, false
		FROM org_members m JOIN orgs o ON o.id = m.org_id WHERE m.user_id = $1::uuid
		UNION ALL
		SELECT 'ws', w.id::text, o.id::text, o.slug, w.slug, wm.role, false
		FROM workspace_members wm
		JOIN workspaces w ON w.id = wm.workspace_id
		JOIN orgs o ON o.id = w.org_id
		JOIN org_members om ON om.org_id = o.id AND om.user_id = wm.user_id
		WHERE wm.user_id = $1::uuid
		UNION ALL
		SELECT 'ws', w.id::text, '', '', w.slug, 'writer', true FROM workspaces w WHERE w.owner_user_id = $1::uuid`,
		userID)
	if err != nil {
		return nil, err
	}
	mb := &membership{orgs: map[string]orgMember{}, ws: map[string]wsMember{}, byPath: map[string]wsMember{},
		expires: s.cache.now().Add(MembershipTTL)}
	for _, x := range rs {
		if x.kind == "org" {
			mb.orgs[x.id] = orgMember{slug: x.orgSlug, role: x.role}
			continue
		}
		mb.ws[x.id] = x.wsMember
		mb.byPath[x.path()] = x.wsMember
	}
	s.cache.put(userID, mb)
	return mb, nil
}

// Me describes the caller and, for a user, what they belong to.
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
