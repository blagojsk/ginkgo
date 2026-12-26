package store

// Which account at an identity provider may sign in as which user
// (docs/design/sign-in.md §3). Only the operator links accounts; signing in
// never creates a user.

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// normHandle accepts "Ana", " ana " and "@ana" alike.
func normHandle(h string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@"))
}

func knownProvider(p string) bool { return p == "google" || p == "github" || p == "oidc" }

// LinkIdentity lets the account with this verified email (google, oidc) or
// login (github) sign in as the user. It replaces the user's earlier link for that
// provider.
func (s *Store) LinkIdentity(ctx context.Context, handle, provider, hint string) error {
	handle, provider = normHandle(handle), strings.ToLower(strings.TrimSpace(provider))
	hint = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(hint, "@")))
	if !knownProvider(provider) {
		return invalid("provider must be google, github or oidc", field("provider", "malformed"))
	}
	if hint == "" || len(hint) > 320 {
		return invalid("give the email (google, oidc) or login (github) to link", field("account", "malformed"))
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var userID string
		if err := tx.QueryRow(ctx, `SELECT id::text FROM users WHERE handle = $1`, handle).Scan(&userID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return notFound("user")
			}
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_identities WHERE user_id = $1 AND provider = $2`,
			userID, provider); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO user_identities (user_id, provider, hint) VALUES ($1, $2, $3)`,
			userID, provider, hint)
		return err
	})
	if isUniqueViolation(err) {
		return apperr.New(apperr.Conflict, "that account is already linked to another user",
			apperr.Details{"resource": "identity"})
	}
	return err
}

// UnlinkIdentity stops the user signing in with that provider.
func (s *Store) UnlinkIdentity(ctx context.Context, handle, provider string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM user_identities i USING users u
		WHERE u.id = i.user_id AND u.handle = $1 AND i.provider = $2`,
		normHandle(handle), strings.ToLower(strings.TrimSpace(provider)))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return notFound("identity")
	}
	return nil
}

// SetOperator lets the user into /admin by signing in, or stops them.
func (s *Store) SetOperator(ctx context.Context, handle string, on bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE users SET operator = $2 WHERE handle = $1`, normHandle(handle), on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return notFound("user")
	}
	return nil
}

// SignedIn is the user an identity resolved to.
type SignedIn struct {
	UserID   string
	Handle   string
	Operator bool
}

// errNotLinked is the answer for an account no operator linked.
var errNotLinked = apperr.New(apperr.Forbidden,
	"this account is not linked to a ginkgo user; ask your operator to link it", apperr.Details{"reason": "not_linked"})

// ResolveIdentity finds the user a provider account signs in as. The first
// sign-in that matches a link by hint binds it to the account's stable
// subject; from then on only the subject matches.
func (s *Store) ResolveIdentity(ctx context.Context, provider, subject, hint string) (*SignedIn, error) {
	var u SignedIn
	err := s.pool.QueryRow(ctx, `
		WITH bound AS (
		  SELECT user_id FROM user_identities WHERE provider = $1 AND subject = $2
		), bind AS (
		  UPDATE user_identities SET subject = $2, bound_at = now()
		  WHERE provider = $1 AND subject IS NULL AND hint = $3 AND $3 <> '' AND NOT EXISTS (SELECT FROM bound)
		  RETURNING user_id
		)
		SELECT u.id::text, u.handle, u.operator FROM users u
		WHERE u.id = (SELECT user_id FROM bound UNION ALL SELECT user_id FROM bind LIMIT 1)`,
		provider, subject, hint).Scan(&u.UserID, &u.Handle, &u.Operator)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotLinked
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}
