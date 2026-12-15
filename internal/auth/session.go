package auth

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/blagojsk/ginkgo/internal/db"
)

// SessionTTL is how long a browser stays signed in.
const SessionTTL = 12 * time.Hour

// querier is what both a pool and a transaction can run.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// OpenSession starts a browser session under an existing credential: the key
// a user typed into /app. It ends when the credential is revoked.
func (a *Auth) OpenSession(ctx context.Context, keyID string) (string, error) {
	return a.issue(ctx, a.pool, keyID, "session", SessionTTL)
}

// SignIn starts a browser session for a user who signed in with a provider,
// under that user's one web credential (created on their first sign-in).
func (a *Auth) SignIn(ctx context.Context, userID string) (string, error) {
	var token string
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		var keyID string
		err := tx.QueryRow(ctx, `
			SELECT id::text FROM api_keys WHERE user_id = $1 AND kind = 'web' AND revoked_at IS NULL
			ORDER BY created_at LIMIT 1`, userID).Scan(&keyID)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `INSERT INTO api_keys (user_id, name, kind) VALUES ($1, 'browser sign-in', 'web')
				RETURNING id::text`, userID).Scan(&keyID)
		}
		if err != nil {
			return err
		}
		token, err = a.issue(ctx, tx, keyID, "session", SessionTTL)
		return err
	})
	return token, err
}

// CloseSession signs a browser out. Every process forgets the session at once.
func (a *Auth) CloseSession(ctx context.Context, token string) error {
	h := Hash(token)
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM oauth_tokens WHERE token_hash = $1 AND kind = 'session'`, h[:])
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return db.Notify(ctx, tx, tokenRevoked+hex.EncodeToString(h[:]))
	})
	if err != nil {
		return err
	}
	a.forget(h)
	return nil
}

// issue stores a new token of kind under a credential and returns it.
func (a *Auth) issue(ctx context.Context, q querier, keyID, kind string, ttl time.Duration) (string, error) {
	token, h := newKey()
	_, err := q.Exec(ctx, `INSERT INTO oauth_tokens (token_hash, key_id, kind, expires_at)
		VALUES ($1, $2, $3, now() + make_interval(secs => $4))`, h[:], keyID, kind, ttl.Seconds())
	if err != nil {
		return "", err
	}
	return token, nil
}
