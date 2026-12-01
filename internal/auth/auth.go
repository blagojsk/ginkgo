// Package auth issues and verifies agent API keys.
//
// A key is "gk_" + 43 base64url characters (32 random bytes). Only its SHA-256
// is stored. Verified keys are cached in memory for CacheTTL so a request costs
// no extra database round trip; a revoked key stops working within that TTL.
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/store"
)

const (
	keyPrefix = "gk_"
	CacheTTL  = 60 * time.Second
)

var ErrUnauthorized = errors.New("invalid or revoked API key")

type Auth struct {
	pool  *pgxpool.Pool
	mu    sync.RWMutex
	cache map[[32]byte]cached
}

type cached struct {
	agent   *store.Agent
	expires time.Time
}

func New(pool *pgxpool.Pool) *Auth {
	return &Auth{pool: pool, cache: map[[32]byte]cached{}}
}

func hash(key string) [32]byte { return sha256.Sum256([]byte(key)) }

// Verify resolves a key to its agent.
func (a *Auth) Verify(ctx context.Context, key string) (*store.Agent, error) {
	if !strings.HasPrefix(key, keyPrefix) || len(key) != len(keyPrefix)+43 {
		return nil, ErrUnauthorized
	}
	h := hash(key)
	now := time.Now()
	a.mu.RLock()
	c, ok := a.cache[h]
	a.mu.RUnlock()
	if ok && now.Before(c.expires) {
		return c.agent, nil
	}

	var ag store.Agent
	err := a.pool.QueryRow(ctx, `
		SELECT id::text, name, space_id::text FROM agents
		WHERE key_hash = $1 AND revoked_at IS NULL`, h[:]).Scan(&ag.ID, &ag.Name, &ag.SpaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	if len(a.cache) > 10000 { // crude bound; agents are few, keys are long-lived
		clear(a.cache)
	}
	a.cache[h] = cached{agent: &ag, expires: now.Add(CacheTTL)}
	a.mu.Unlock()
	return &ag, nil
}

// --- admin operations, used by the CLI on the host -------------------------

// CreateAgent creates the space if needed and returns the new agent and its
// key. The key is shown once; only its hash is kept.
func CreateAgent(ctx context.Context, pool *pgxpool.Pool, space, name string) (*store.Agent, string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, "", err
	}
	key := keyPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	h := hash(key)

	var ag store.Agent
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO spaces (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, space); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			INSERT INTO agents (space_id, name, key_hash)
			SELECT id, $2, $3 FROM spaces WHERE name = $1
			RETURNING id::text, name, space_id::text`, space, name, h[:]).Scan(&ag.ID, &ag.Name, &ag.SpaceID)
	})
	if err != nil {
		return nil, "", err
	}
	return &ag, key, nil
}

// RevokeAgent disables an agent's key. Its memories stay.
func RevokeAgent(ctx context.Context, pool *pgxpool.Pool, space, name string) error {
	tag, err := pool.Exec(ctx, `
		UPDATE agents SET revoked_at = now()
		WHERE name = $2 AND revoked_at IS NULL
		  AND space_id = (SELECT id FROM spaces WHERE name = $1)`, space, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errors.New("no active agent with that name in that space")
	}
	return nil
}

type AgentRow struct {
	Space, Name, ID string
	Created         time.Time
	Revoked         *time.Time
	Memories        int64
}

func ListAgents(ctx context.Context, pool *pgxpool.Pool) ([]AgentRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT s.name, a.name, a.id::text, a.created_at, a.revoked_at,
		       (SELECT count(*) FROM memories m WHERE m.owner_id = a.id)
		FROM agents a JOIN spaces s ON s.id = a.space_id
		ORDER BY s.name, a.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AgentRow, error) {
		var x AgentRow
		err := r.Scan(&x.Space, &x.Name, &x.ID, &x.Created, &x.Revoked, &x.Memories)
		return x, err
	})
}
