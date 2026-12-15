package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// flowTTL is how long a browser may take to sign in with a provider.
const flowTTL = 10 * time.Minute

// Flow is a browser's sign-in with a provider, between leaving ginkgo and
// coming back (docs/design/sign-in.md §5).
type Flow struct {
	Provider string
	Verifier string // PKCE verifier for the provider
	Nonce    string
	Purpose  string // app | admin | oauth
	// Request is the authorization request to resume, for purpose oauth.
	Request json.RawMessage
}

// errFlow covers every way a sign-in can't be resumed: unknown, expired,
// already finished or started in another browser.
var errFlow = apperr.New(apperr.Unauthorized, "this sign-in expired or was started elsewhere; start again", nil)

// StartFlow records a sign-in. It returns the state to send to the provider
// and a secret for the browser's cookie; both are needed to finish it.
func (a *Auth) StartFlow(ctx context.Context, f Flow) (state, browser string, err error) {
	state, sh := newKey()
	browser, bh := newKey()
	_, err = a.pool.Exec(ctx, `INSERT INTO sign_ins (state_hash, browser_hash, provider, verifier, nonce, purpose,
		request, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7, now() + make_interval(secs => $8))`,
		sh[:], bh[:], f.Provider, f.Verifier, f.Nonce, f.Purpose, f.Request, flowTTL.Seconds())
	if err != nil {
		return "", "", err
	}
	return state, browser, nil
}

// FinishFlow ends a sign-in, once: the state must come back with the cookie of
// the browser that started it.
func (a *Auth) FinishFlow(ctx context.Context, state, browser string) (*Flow, error) {
	sh, bh := Hash(state), Hash(browser)
	var f Flow
	var want []byte
	var live bool
	err := a.pool.QueryRow(ctx, `DELETE FROM sign_ins WHERE state_hash = $1
		RETURNING browser_hash, provider, verifier, nonce, purpose, request, expires_at > now()`, sh[:]).
		Scan(&want, &f.Provider, &f.Verifier, &f.Nonce, &f.Purpose, &f.Request, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errFlow
	}
	if err != nil {
		return nil, err
	}
	if !live || subtle.ConstantTimeCompare(want, bh[:]) != 1 {
		return nil, errFlow
	}
	return &f, nil
}

// NewSecret is a random value for a PKCE verifier or a nonce.
func NewSecret() string {
	s, _ := newKey()
	return s[len(keyPrefix):]
}
