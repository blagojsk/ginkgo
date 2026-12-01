// Package auth issues and verifies API keys.
//
// A key is "gk_" + 43 base64url characters (32 random bytes) and acts as a
// user, or as an org (optionally pinned to one org workspace). Only its
// SHA-256 is stored. Verified keys are cached for CacheTTL so a request costs
// no extra round trip; revoking through this process evicts at once.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/store"
)

const (
	keyPrefix = "gk_"
	CacheTTL  = 60 * time.Second
)

var (
	ErrUnauthorized = errors.New("invalid or revoked API key")
	ErrBadRequest   = errors.New("bad request")
)

type Auth struct {
	pool  *pgxpool.Pool
	mu    sync.RWMutex
	cache map[[32]byte]cached
}

type cached struct {
	p       *store.Principal
	expires time.Time
}

func New(pool *pgxpool.Pool) *Auth { return &Auth{pool: pool, cache: map[[32]byte]cached{}} }

func hash(key string) [32]byte { return sha256.Sum256([]byte(key)) }

// Verify resolves a key to its principal.
func (a *Auth) Verify(ctx context.Context, key string) (*store.Principal, error) {
	if !strings.HasPrefix(key, keyPrefix) || len(key) != len(keyPrefix)+43 {
		return nil, ErrUnauthorized
	}
	h := hash(key)
	now := time.Now()
	a.mu.RLock()
	c, ok := a.cache[h]
	a.mu.RUnlock()
	if ok && now.Before(c.expires) {
		return c.p, nil
	}
	var p store.Principal
	var userID, handle, orgID, orgSlug, wsID, wsSlug *string
	err := a.pool.QueryRow(ctx, `
		SELECT k.id::text, k.name, u.id::text, u.handle, o.id::text, o.slug, w.id::text, w.slug
		FROM api_keys k
		LEFT JOIN users u ON u.id = k.user_id
		LEFT JOIN orgs o ON o.id = k.org_id
		LEFT JOIN workspaces w ON w.id = k.workspace_id
		WHERE k.key_hash = $1 AND k.revoked_at IS NULL`, h[:]).
		Scan(&p.KeyID, &p.KeyName, &userID, &handle, &orgID, &orgSlug, &wsID, &wsSlug)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	p.UserID, p.Handle, p.OrgID, p.OrgSlug, p.WorkspaceID = deref(userID), deref(handle), deref(orgID), deref(orgSlug), deref(wsID)
	if wsSlug != nil {
		p.Workspace = p.OrgSlug + "/" + *wsSlug
	}
	a.mu.Lock()
	if len(a.cache) > 10000 {
		clear(a.cache)
	}
	a.cache[h] = cached{p: &p, expires: now.Add(CacheTTL)}
	a.mu.Unlock()
	return &p, nil
}

func (a *Auth) evict(keyID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for h, c := range a.cache {
		if c.p.KeyID == keyID {
			delete(a.cache, h)
		}
	}
}

func newKey() (string, [32]byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", raw, err
	}
	key := keyPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	return key, hash(key), nil
}

type Key struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Owner     string     `json:"owner"` // "@handle", "org" or "org/workspace"
	Kind      string     `json:"kind"`  // user | org | workspace
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

func badRequest(msg string) error { return errors.Join(ErrBadRequest, errors.New(msg)) }

// CreateUserKey issues a key that acts as the user.
func (a *Auth) CreateUserKey(ctx context.Context, handle, name string) (*Key, string, error) {
	handle = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
	return a.create(ctx, name, `
		INSERT INTO api_keys (user_id, name, key_hash) SELECT id, $2, $3 FROM users WHERE handle = $1
		RETURNING id::text, created_at`, handle, "@"+handle, "user")
}

// CreateOrgKey issues a key that acts as the org, or at the level of one of
// its workspaces when owner is "org/workspace".
func (a *Auth) CreateOrgKey(ctx context.Context, owner, name string) (*Key, string, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	if !strings.Contains(owner, "/") {
		return a.create(ctx, name, `
			INSERT INTO api_keys (org_id, name, key_hash) SELECT id, $2, $3 FROM orgs WHERE slug = $1
			RETURNING id::text, created_at`, owner, owner, "org")
	}
	return a.create(ctx, name, `
		INSERT INTO api_keys (org_id, workspace_id, name, key_hash)
		SELECT o.id, w.id, $2, $3 FROM orgs o JOIN workspaces w ON w.org_id = o.id
		WHERE o.slug = split_part($1, '/', 1) AND w.slug = split_part($1, '/', 2)
		RETURNING id::text, created_at`, owner, owner, "workspace")
}

func (a *Auth) create(ctx context.Context, name, sql, ownerArg, ownerLabel, kind string) (*Key, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return nil, "", badRequest("key name must be 1-128 characters")
	}
	key, h, err := newKey()
	if err != nil {
		return nil, "", err
	}
	k := Key{Name: name, Owner: ownerLabel, Kind: kind}
	err = a.pool.QueryRow(ctx, sql, ownerArg, name, h[:]).Scan(&k.ID, &k.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", badRequest("no such " + kind)
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23514" {
		return nil, "", badRequest("invalid key")
	}
	if err != nil {
		return nil, "", err
	}
	return &k, key, nil
}

func (a *Auth) RevokeKey(ctx context.Context, id string) error {
	tag, err := a.pool.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id::text = $1 AND revoked_at IS NULL`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return badRequest("no active key with that id")
	}
	a.evict(id)
	return nil
}

func (a *Auth) ListKeys(ctx context.Context) ([]Key, error) {
	rows, err := a.pool.Query(ctx, `
		SELECT k.id::text, k.name,
		       CASE WHEN u.id IS NOT NULL THEN '@' || u.handle
		            WHEN w.id IS NOT NULL THEN o.slug || '/' || w.slug ELSE o.slug END AS owner,
		       CASE WHEN u.id IS NOT NULL THEN 'user' WHEN w.id IS NOT NULL THEN 'workspace' ELSE 'org' END,
		       k.created_at, k.revoked_at
		FROM api_keys k
		LEFT JOIN users u ON u.id = k.user_id
		LEFT JOIN orgs o ON o.id = k.org_id
		LEFT JOIN workspaces w ON w.id = k.workspace_id
		ORDER BY k.revoked_at IS NOT NULL, owner, k.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Key, error) {
		var k Key
		return k, r.Scan(&k.ID, &k.Name, &k.Owner, &k.Kind, &k.CreatedAt, &k.RevokedAt)
	})
}
