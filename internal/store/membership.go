package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/db"
)

// MembershipTTL bounds how stale a cached membership can get when a change
// made elsewhere is not announced to this process (its listener is down).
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
	gen uint64 // counts invalidations
	now func() time.Time
}

// get returns the cached membership, if fresh, and the generation to hand
// put after looking it up.
func (c *accessCache) get(userID string) (*membership, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if mb := c.m[userID]; mb != nil && c.now().Before(mb.expires) {
		return mb, c.gen
	}
	return nil, c.gen
}

// put caches mb unless an invalidation came after the lookup: mb may predate it.
func (c *accessCache) put(userID string, mb *membership, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	c.m[userID] = mb
}

func (c *accessCache) evict(userID string) {
	c.mu.Lock()
	delete(c.m, userID)
	c.gen++
	c.mu.Unlock()
}

// InvalidateAccess drops every cached membership.
func (s *Store) InvalidateAccess() {
	s.cache.mu.Lock()
	clear(s.cache.m)
	s.cache.gen++
	s.cache.mu.Unlock()
}

// accessChanged prefixes the id of a user whose memberships changed, in an
// announcement on db.Channel.
const accessChanged = "user:"

// Invalidate applies an announcement made on db.Channel by any process.
func (s *Store) Invalidate(payload string) {
	if userID, ok := strings.CutPrefix(payload, accessChanged); ok {
		s.cache.evict(userID)
	}
}

// changeAccess runs write in a transaction that, on commit, announces that the
// memberships of the user it returns changed; "" announces nothing.
func (s *Store) changeAccess(ctx context.Context, write func(tx pgx.Tx) (userID string, err error)) error {
	var userID string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if userID, err = write(tx); err != nil || userID == "" {
			return err
		}
		return db.Notify(ctx, tx, accessChanged+userID)
	})
	if err == nil && userID != "" {
		s.cache.evict(userID)
	}
	return err
}

func (s *Store) membership(ctx context.Context, userID string) (*membership, error) {
	mb, gen := s.cache.get(userID)
	if mb != nil {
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
	mb = &membership{orgs: map[string]orgMember{}, ws: map[string]wsMember{}, byPath: map[string]wsMember{},
		expires: s.cache.now().Add(MembershipTTL)}
	for _, x := range rs {
		if x.kind == "org" {
			mb.orgs[x.id] = orgMember{slug: x.orgSlug, role: x.role}
			continue
		}
		mb.ws[x.id] = x.wsMember
		mb.byPath[x.path()] = x.wsMember
	}
	s.cache.put(userID, mb, gen)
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

// WhoAmI describes the caller from the workspace context ref. Like any read,
// it never creates the personal workspace it names.
func (s *Store) WhoAmI(ctx context.Context, p *Principal, ref string) (*WhoAmI, error) {
	me, err := s.Me(ctx, p)
	if err != nil {
		return nil, err
	}
	who := &WhoAmI{Caller: p, Orgs: me.Orgs, Workspaces: me.Workspaces, WritableLayers: []string{}}
	if !p.isUser() {
		who.Orgs, who.Workspaces = map[string]string{}, map[string]string{}
	}
	w, err := s.resolveWorkspace(ctx, p, ref)
	if refused, ok := errors.AsType[*apperr.Error](err); ok {
		who.WorkspaceError = refused // nothing can be written from an unusable context
		return who, nil
	}
	if err != nil {
		return nil, err
	}
	if w != nil {
		who.Workspace = &w.path
	}
	if who.WritableLayers, who.WritableOrgs, err = s.writableLayers(ctx, p, w); err != nil {
		return nil, err
	}
	return who, nil
}
