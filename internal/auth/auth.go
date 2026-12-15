// Package auth issues and verifies credentials (docs/design/sign-in.md).
//
// A credential is a row in api_keys and acts as a user, or as an org
// (optionally pinned to one org workspace). Its secret is an API key, or the
// OAuth tokens and browser sessions issued under it. Every secret is "gk_" +
// 43 base64url characters (32 random bytes); only its SHA-256 is stored, and
// lookups go by that hash, so the secret itself is never compared. Verified
// secrets are cached for up to CacheTTL so a request costs no extra round
// trip; a revocation is announced, so every process evicts at once.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/store"
)

const (
	keyPrefix = "gk_"
	keyLen    = len(keyPrefix) + 43
	// CacheTTL bounds how long a revoked key keeps working here when the
	// announcement is missed (this process's listener is down).
	CacheTTL  = 60 * time.Second
	maxCached = 10000
)

var errUnauthorized = apperr.New(apperr.Unauthorized, "invalid or revoked API key", nil)

// use is what a secret proves: a bearer key or access token (/v1, /mcp), or
// a browser session (/app, /admin). A refresh token proves neither.
type use string

const (
	asBearer  use = "bearer"
	asSession use = "session"
)

type Auth struct {
	pool *pgxpool.Pool
	now  func() time.Time

	mu        sync.RWMutex
	cache     map[[32]byte]cached
	gen       uint64 // counts invalidations
	maxCached int
}

type cached struct {
	p       *store.Principal
	use     use
	expires time.Time
}

func New(pool *pgxpool.Pool) *Auth {
	return &Auth{pool: pool, now: time.Now, cache: map[[32]byte]cached{}, maxCached: maxCached}
}

// Hash is the SHA-256 a key or token is stored and looked up by.
func Hash(key string) [32]byte { return sha256.Sum256([]byte(key)) }

// Verify resolves a bearer secret, an API key or an OAuth access token, to its
// principal.
func (a *Auth) Verify(ctx context.Context, key string) (*store.Principal, error) {
	return a.verify(ctx, key, asBearer)
}

// VerifySession resolves a browser session's token to its principal.
func (a *Auth) VerifySession(ctx context.Context, token string) (*store.Principal, error) {
	return a.verify(ctx, token, asSession)
}

func (a *Auth) verify(ctx context.Context, key string, want use) (*store.Principal, error) {
	if !strings.HasPrefix(key, keyPrefix) || len(key) != keyLen {
		return nil, errUnauthorized
	}
	h := Hash(key)
	hit, gen := a.lookup(h)
	if hit != nil {
		if hit.use != want {
			return nil, errUnauthorized
		}
		return hit.p, nil
	}
	var p store.Principal
	var got use
	var expires *time.Time
	var userID, handle, orgID, orgSlug, wsID, wsSlug *string
	err := a.pool.QueryRow(ctx, `
		SELECT k.id::text, k.name, u.id::text, u.handle, coalesce(u.operator, false),
		       o.id::text, o.slug, w.id::text, w.slug, x.use, x.expires_at
		FROM (SELECT id AS key_id, 'bearer' AS use, NULL::timestamptz AS expires_at
		      FROM api_keys WHERE key_hash = $1
		      UNION ALL
		      SELECT key_id, CASE kind WHEN 'access' THEN 'bearer' ELSE kind END, expires_at
		      FROM oauth_tokens WHERE token_hash = $1 AND expires_at > now()) x
		JOIN api_keys k ON k.id = x.key_id
		LEFT JOIN users u ON u.id = k.user_id
		LEFT JOIN orgs o ON o.id = k.org_id
		LEFT JOIN workspaces w ON w.id = k.workspace_id
		WHERE k.revoked_at IS NULL`, h[:]).
		Scan(&p.KeyID, &p.KeyName, &userID, &handle, &p.Operator, &orgID, &orgSlug, &wsID, &wsSlug, &got, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errUnauthorized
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
	p.UserID, p.Handle, p.OrgID, p.OrgSlug = deref(userID), deref(handle), deref(orgID), deref(orgSlug)
	p.WorkspaceID = deref(wsID)
	if wsSlug != nil {
		p.Workspace = p.OrgSlug + "/" + *wsSlug
	}
	a.put(h, cached{p: &p, use: got, expires: a.cacheUntil(expires)}, gen)
	if got != want {
		return nil, errUnauthorized
	}
	return &p, nil
}

// cacheUntil keeps a token cached no longer than it lives.
func (a *Auth) cacheUntil(expires *time.Time) time.Time {
	until := a.now().Add(CacheTTL)
	if expires != nil && expires.Before(until) {
		return *expires
	}
	return until
}

// lookup returns the cached principal, if fresh, and the generation to hand
// put after looking it up.
func (a *Auth) lookup(h [32]byte) (*cached, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if c, ok := a.cache[h]; ok && a.now().Before(c.expires) {
		return &c, a.gen
	}
	return nil, a.gen
}

// put caches c unless an invalidation came after the lookup: c may predate it.
func (a *Auth) put(h [32]byte, c cached, gen uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if gen != a.gen {
		return
	}
	if len(a.cache) >= a.maxCached {
		clear(a.cache)
	}
	a.cache[h] = c
}

// Announcements on db.Channel: a revoked credential's id, or the hex SHA-256
// of a token that was withdrawn on its own (a closed session).
const (
	keyRevoked   = "key:"
	tokenRevoked = "token:"
)

// Invalidate applies an announcement made on db.Channel by any process.
func (a *Auth) Invalidate(payload string) {
	if keyID, ok := strings.CutPrefix(payload, keyRevoked); ok {
		a.evict(keyID)
	}
	if h, ok := strings.CutPrefix(payload, tokenRevoked); ok {
		if b, err := hex.DecodeString(h); err == nil && len(b) == sha256.Size {
			a.forget([32]byte(b))
		}
	}
}

// forget drops one cached secret.
func (a *Auth) forget(h [32]byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gen++
	delete(a.cache, h)
}

// InvalidateAll drops every cached key.
func (a *Auth) InvalidateAll() {
	a.mu.Lock()
	clear(a.cache)
	a.gen++
	a.mu.Unlock()
}

func (a *Auth) evict(keyID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gen++
	for h, c := range a.cache {
		if c.p.KeyID == keyID {
			delete(a.cache, h)
		}
	}
}

func newKey() (string, [32]byte) {
	var raw [32]byte
	rand.Read(raw[:]) // never fails: crypto/rand crashes the program instead
	key := keyPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	return key, Hash(key)
}

type Key struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Owner string `json:"owner"` // "@handle", "org" or "org/workspace"
	Kind  string `json:"kind"`  // user | org | workspace
	// Type is how the credential's secret is carried: key, oauth (an MCP
	// client the user approved) or web (browser sign-ins).
	Type      string     `json:"type"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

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
		return nil, "", apperr.New(apperr.Invalid, "key name must be 1-128 characters",
			apperr.Details{"field": "name", "reason": "malformed"})
	}
	key, h := newKey()
	k := Key{Name: name, Owner: ownerLabel, Kind: kind, Type: "key"}
	err := a.pool.QueryRow(ctx, sql, ownerArg, name, h[:]).Scan(&k.ID, &k.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", apperr.New(apperr.Invalid, "no such "+kind,
			apperr.Details{"field": "owner", "reason": "not_found"})
	}
	if err != nil {
		return nil, "", err
	}
	return &k, key, nil
}

func (a *Auth) RevokeKey(ctx context.Context, id string) error {
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE api_keys SET revoked_at = now() WHERE id::text = $1 AND revoked_at IS NULL`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(apperr.Invalid, "no active key with that id",
				apperr.Details{"field": "id", "reason": "not_found"})
		}
		return db.Notify(ctx, tx, keyRevoked+id)
	})
	if err != nil {
		return err
	}
	a.evict(id)
	return nil
}

func (a *Auth) ListKeys(ctx context.Context) ([]Key, error) {
	rows, _ := a.pool.Query(ctx, `
		SELECT k.id::text, k.name,
		       CASE WHEN u.id IS NOT NULL THEN '@' || u.handle
		            WHEN w.id IS NOT NULL THEN o.slug || '/' || w.slug ELSE o.slug END AS owner,
		       CASE WHEN u.id IS NOT NULL THEN 'user' WHEN w.id IS NOT NULL THEN 'workspace' ELSE 'org' END,
		       k.kind, k.created_at, k.revoked_at
		FROM api_keys k
		LEFT JOIN users u ON u.id = k.user_id
		LEFT JOIN orgs o ON o.id = k.org_id
		LEFT JOIN workspaces w ON w.id = k.workspace_id
		ORDER BY k.revoked_at IS NOT NULL, owner, k.name`)
	// pgx reports a failed Query through the rows as well.
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Key, error) {
		var k Key
		return k, r.Scan(&k.ID, &k.Name, &k.Owner, &k.Kind, &k.Type, &k.CreatedAt, &k.RevokedAt)
	})
}
