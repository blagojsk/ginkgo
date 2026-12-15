package auth

// ginkgo as an OAuth 2.1 authorization server for MCP clients
// (docs/design/sign-in.md §4). Clients are public (no secret) and must use
// PKCE S256; codes, access and refresh tokens are stored as SHA-256 only.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/db"
)

const (
	AccessTTL  = time.Hour
	RefreshTTL = 30 * 24 * time.Hour
	codeTTL    = time.Minute
	// unusedClientTTL is how long a registered client that nobody approved
	// is kept: registration is open, so it must not grow the database.
	unusedClientTTL = 24 * time.Hour
	maxRedirectURIs = 8
	maxRedirectLen  = 2000
	maxClientName   = 128
)

// OAuthError is an error the token and registration endpoints report in the
// RFC 6749 form: a code such as invalid_grant and a description.
type OAuthError struct {
	Code        string
	Description string
}

func (e *OAuthError) Error() string { return e.Code + ": " + e.Description }

func oauthErr(code, desc string) error { return &OAuthError{Code: code, Description: desc} }

// Client is a registered OAuth client: one install of an MCP client.
type Client struct {
	ID           string   `json:"client_id"`
	Name         string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// Tokens is what a successful token request returns.
type Tokens struct {
	Access    string
	Refresh   string
	ExpiresIn int // seconds the access token lives
}

// ValidRedirectURI accepts https URLs and loopback http URLs (RFC 8252), with
// no fragment.
func ValidRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxRedirectLen || u.Fragment != "" || u.Host == "" || u.User != nil {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && isLoopback(u.Hostname())
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// RedirectMatches reports whether got is the registered URI, or the same
// loopback URI on another port: a native app picks its port when it starts.
func RedirectMatches(registered, got string) bool {
	if registered == got {
		return true
	}
	r, err1 := url.Parse(registered)
	g, err2 := url.Parse(got)
	return err1 == nil && err2 == nil && r.Scheme == "http" && g.Scheme == "http" &&
		isLoopback(r.Hostname()) && r.Hostname() == g.Hostname() && r.Path == g.Path && r.RawQuery == g.RawQuery
}

// RegisterClient records a new public client (RFC 7591).
func (a *Auth) RegisterClient(ctx context.Context, name string, redirectURIs []string) (*Client, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "MCP client"
	}
	if len(name) > maxClientName {
		return nil, oauthErr("invalid_client_metadata", "client_name is too long")
	}
	if len(redirectURIs) == 0 || len(redirectURIs) > maxRedirectURIs {
		return nil, oauthErr("invalid_redirect_uri", "give 1 to 8 redirect_uris")
	}
	for _, u := range redirectURIs {
		if !ValidRedirectURI(u) {
			return nil, oauthErr("invalid_redirect_uri", "redirect_uris must be https or loopback http: "+u)
		}
	}
	c := Client{Name: name, RedirectURIs: redirectURIs}
	if err := a.purge(ctx); err != nil {
		return nil, err
	}
	err := a.pool.QueryRow(ctx, `INSERT INTO oauth_clients (name, redirect_uris) VALUES ($1, $2) RETURNING id::text`,
		c.Name, c.RedirectURIs).Scan(&c.ID)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// errNoClient is the answer for an unknown or malformed client id.
var errNoClient = oauthErr("invalid_client", "unknown client")

// Client returns a registered client.
func (a *Auth) Client(ctx context.Context, id string) (*Client, error) {
	c := Client{ID: id}
	err := a.pool.QueryRow(ctx, `SELECT name, redirect_uris FROM oauth_clients WHERE id::text = $1`, id).
		Scan(&c.Name, &c.RedirectURIs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoClient
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// IssueCode records the user's approval of a client as a one-time code.
func (a *Auth) IssueCode(ctx context.Context, clientID, userID, redirectURI, challenge string) (string, error) {
	code, h := newKey()
	_, err := a.pool.Exec(ctx, `INSERT INTO oauth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge,
		expires_at) VALUES ($1, $2, $3, $4, $5, now() + make_interval(secs => $6))`,
		h[:], clientID, userID, redirectURI, challenge, codeTTL.Seconds())
	if err != nil {
		return "", err
	}
	return code, nil
}

// ExchangeCode turns a code into tokens under a new oauth credential, which
// replaces the user's earlier one for the same client.
func (a *Auth) ExchangeCode(ctx context.Context, code, clientID, redirectURI, verifier string) (*Tokens, error) {
	h := Hash(code)
	// The code is spent by this request whatever its outcome.
	var userID, wantRedirect, challenge, codeClient string
	var live bool
	err := a.pool.QueryRow(ctx, `DELETE FROM oauth_codes WHERE code_hash = $1
		RETURNING user_id::text, client_id::text, redirect_uri, code_challenge, expires_at > now()`, h[:]).
		Scan(&userID, &codeClient, &wantRedirect, &challenge, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oauthErr("invalid_grant", "unknown or used code")
	}
	if err != nil {
		return nil, err
	}
	switch {
	case !live:
		return nil, oauthErr("invalid_grant", "the code expired")
	case codeClient != clientID:
		return nil, oauthErr("invalid_grant", "the code was issued to another client")
	case wantRedirect != redirectURI:
		return nil, oauthErr("invalid_grant", "redirect_uri differs from the authorization request")
	case !pkceMatches(challenge, verifier):
		return nil, oauthErr("invalid_grant", "code_verifier does not match")
	}
	var t *Tokens
	var replaced []string
	err = pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, `UPDATE api_keys SET revoked_at = now()
			WHERE user_id = $1 AND client_id = $2 AND kind = 'oauth' AND revoked_at IS NULL RETURNING id::text`,
			userID, clientID)
		var err error
		replaced, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range replaced {
			if err := db.Notify(ctx, tx, keyRevoked+id); err != nil {
				return err
			}
		}
		var keyID string
		err = tx.QueryRow(ctx, `INSERT INTO api_keys (user_id, client_id, name, kind)
			SELECT $1, id, name, 'oauth' FROM oauth_clients WHERE id = $2 RETURNING id::text`, userID, clientID).
			Scan(&keyID)
		if err != nil {
			return err
		}
		t, err = a.pair(ctx, tx, keyID)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, id := range replaced {
		a.evict(id)
	}
	return t, a.purge(ctx)
}

// Refresh rotates a refresh token. A refresh token works once: presenting a
// used one means two parties hold it, so the whole credential is revoked.
func (a *Auth) Refresh(ctx context.Context, refresh, clientID string) (*Tokens, error) {
	h := Hash(refresh)
	var t *Tokens
	var stolen string
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		var keyID, keyClient string
		var used, live, revoked bool
		err := tx.QueryRow(ctx, `
			SELECT k.id::text, k.client_id::text, t.used_at IS NOT NULL, t.expires_at > now(), k.revoked_at IS NOT NULL
			FROM oauth_tokens t JOIN api_keys k ON k.id = t.key_id
			WHERE t.token_hash = $1 AND t.kind = 'refresh' FOR UPDATE OF t`, h[:]).
			Scan(&keyID, &keyClient, &used, &live, &revoked)
		if errors.Is(err, pgx.ErrNoRows) {
			return oauthErr("invalid_grant", "unknown refresh token")
		}
		if err != nil {
			return err
		}
		switch {
		case keyClient != clientID:
			return oauthErr("invalid_grant", "the refresh token was issued to another client")
		case revoked:
			return oauthErr("invalid_grant", "access was revoked")
		case used:
			stolen = keyID
			return nil
		case !live:
			return oauthErr("invalid_grant", "the refresh token expired")
		}
		if _, err := tx.Exec(ctx, `UPDATE oauth_tokens SET used_at = now() WHERE token_hash = $1`, h[:]); err != nil {
			return err
		}
		t, err = a.pair(ctx, tx, keyID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if stolen != "" {
		if err := a.RevokeKey(ctx, stolen); err != nil {
			return nil, err
		}
		return nil, oauthErr("invalid_grant", "the refresh token was already used; access is revoked")
	}
	return t, a.purge(ctx)
}

// RevokeToken ends the credential an access or refresh token belongs to
// (RFC 7009). An unknown token is not an error.
func (a *Auth) RevokeToken(ctx context.Context, token string) error {
	h := Hash(token)
	var keyID string
	err := a.pool.QueryRow(ctx, `SELECT t.key_id::text FROM oauth_tokens t JOIN api_keys k ON k.id = t.key_id
		WHERE t.token_hash = $1 AND t.kind IN ('access', 'refresh') AND k.revoked_at IS NULL`, h[:]).Scan(&keyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return a.RevokeKey(ctx, keyID)
}

// pair issues an access and a refresh token under a credential.
func (a *Auth) pair(ctx context.Context, q querier, keyID string) (*Tokens, error) {
	access, err := a.issue(ctx, q, keyID, "access", AccessTTL)
	if err != nil {
		return nil, err
	}
	refresh, err := a.issue(ctx, q, keyID, "refresh", RefreshTTL)
	if err != nil {
		return nil, err
	}
	return &Tokens{Access: access, Refresh: refresh, ExpiresIn: int(AccessTTL / time.Second)}, nil
}

// purge deletes expired tokens, codes and sign-ins, and clients nobody
// approved within unusedClientTTL.
func (a *Auth) purge(ctx context.Context) error {
	_, err := a.pool.Exec(ctx, `
		WITH tokens AS (DELETE FROM oauth_tokens WHERE expires_at < now()),
		     codes AS (DELETE FROM oauth_codes WHERE expires_at < now()),
		     flows AS (DELETE FROM sign_ins WHERE expires_at < now())
		DELETE FROM oauth_clients c WHERE c.created_at < now() - make_interval(secs => $1)
		  AND NOT EXISTS (SELECT FROM api_keys k WHERE k.client_id = c.id)
		  AND NOT EXISTS (SELECT FROM oauth_codes o WHERE o.client_id = c.id)`, unusedClientTTL.Seconds())
	return err
}

// pkceMatches checks an S256 code challenge (RFC 7636).
func pkceMatches(challenge, verifier string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(Challenge(verifier)), []byte(challenge)) == 1
}

// Challenge is the S256 code challenge for a verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
