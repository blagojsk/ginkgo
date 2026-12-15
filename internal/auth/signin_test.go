package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

const loopback = "http://localhost:4242/callback"

type signInEnv struct {
	a    *auth.Auth
	st   *store.Store
	pool *pgxpool.Pool
	ana  string // user id
}

func signInSetup(t *testing.T) *signInEnv {
	t.Helper()
	pool := testdb.Pool(t)
	st := store.New(pool)
	u, err := st.CreateUser(context.Background(), "ana", "")
	testdb.Must(t, err)
	return &signInEnv{a: auth.New(pool), st: st, pool: pool, ana: u.ID}
}

func (e *signInEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := e.pool.Exec(context.Background(), sql, args...)
	testdb.Must(t, err)
}

func oauthCode(t *testing.T, err error, want string) {
	t.Helper()
	e, ok := errors.AsType[*auth.OAuthError](err)
	if !ok || e.Code != want {
		t.Errorf("got %v, want OAuth error %s", err, want)
	}
	if ok && !strings.HasPrefix(e.Error(), want+": ") {
		t.Errorf("Error() = %q", e.Error())
	}
}

func unauthorized(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, apperr.ErrUnauthorized) {
		t.Errorf("%s: got %v, want unauthorized", what, err)
	}
}

func TestSessions(t *testing.T) {
	e, ctx := signInSetup(t), context.Background()
	key, secret, err := e.a.CreateUserKey(ctx, "ana", "laptop")
	testdb.Must(t, err)

	// A session under a key: a session, never a bearer token, and the key
	// never a session.
	s1, err := e.a.OpenSession(ctx, key.ID)
	testdb.Must(t, err)
	_, err = e.a.Verify(ctx, s1)
	unauthorized(t, "session as bearer, from the database", err)
	p, err := e.a.VerifySession(ctx, s1)
	testdb.Must(t, err)
	if p.KeyID != key.ID || p.Handle != "ana" || p.Operator {
		t.Errorf("session principal: %+v", p)
	}
	_, err = e.a.Verify(ctx, s1)
	unauthorized(t, "session as bearer, from the cache", err)
	_, err = e.a.VerifySession(ctx, secret)
	unauthorized(t, "key as session", err)

	// Browser sign-ins share one web credential per user.
	w1, err := e.a.SignIn(ctx, e.ana)
	testdb.Must(t, err)
	w2, err := e.a.SignIn(ctx, e.ana)
	testdb.Must(t, err)
	p1, err := e.a.VerifySession(ctx, w1)
	testdb.Must(t, err)
	p2, err := e.a.VerifySession(ctx, w2)
	testdb.Must(t, err)
	if p1.KeyID != p2.KeyID || p1.KeyName != "browser sign-in" {
		t.Errorf("two sign-ins: %+v and %+v", p1, p2)
	}
	keys, err := e.a.ListKeys(ctx)
	testdb.Must(t, err)
	types := map[string]int{}
	for _, k := range keys {
		types[k.Type]++
	}
	if types["key"] != 1 || types["web"] != 1 {
		t.Errorf("credential types: %v", types)
	}

	// The operator flag rides on the principal.
	testdb.Must(t, e.st.SetOperator(ctx, "ana", true))
	e.a.InvalidateAll()
	if p, err := e.a.VerifySession(ctx, w1); err != nil || !p.Operator {
		t.Errorf("operator: %+v, %v", p, err)
	}

	// Signing out ends that session only; twice is fine.
	testdb.Must(t, e.a.CloseSession(ctx, w1))
	testdb.Must(t, e.a.CloseSession(ctx, w1))
	_, err = e.a.VerifySession(ctx, w1)
	unauthorized(t, "closed session", err)
	if _, err := e.a.VerifySession(ctx, w2); err != nil {
		t.Errorf("the other session ended too: %v", err)
	}

	// Revoking the key ends its sessions.
	testdb.Must(t, e.a.RevokeKey(ctx, key.ID))
	_, err = e.a.VerifySession(ctx, s1)
	unauthorized(t, "session of a revoked key", err)

	// An expired session is refused, and one about to expire is cached no
	// longer than it lives.
	s3, err := e.a.SignIn(ctx, e.ana)
	testdb.Must(t, err)
	e.exec(t, `UPDATE oauth_tokens SET expires_at = now() + interval '1 second' WHERE kind = 'session'`)
	testdb.Must(t, func() error { _, err := e.a.VerifySession(ctx, s3); return err }())
	e.exec(t, `UPDATE oauth_tokens SET expires_at = now() - interval '1 second' WHERE kind = 'session'`)
	e.a.InvalidateAll()
	_, err = e.a.VerifySession(ctx, s3)
	unauthorized(t, "expired session", err)
	_, err = e.a.VerifySession(ctx, "not-a-token")
	unauthorized(t, "malformed", err)
}

func TestRedirectURIs(t *testing.T) {
	for uri, ok := range map[string]bool{
		"https://app.example.com/cb":                         true,
		"http://localhost:1234/callback":                     true,
		"http://127.0.0.1/cb":                                true,
		"http://[::1]:9/cb":                                  true,
		"http://example.com/cb":                              false,
		"https://app.example.com/cb#frag":                    false,
		"https://user@app.example.com/":                      false,
		"/relative":                                          false,
		"javascript:alert(1)":                                false,
		"https://%zz":                                        false,
		"https://a.example.com/" + strings.Repeat("x", 2000): false,
	} {
		if got := auth.ValidRedirectURI(uri); got != ok {
			t.Errorf("ValidRedirectURI(%q) = %v", uri, got)
		}
	}
	for _, c := range []struct {
		registered, got string
		ok              bool
	}{
		{loopback, loopback, true},
		{loopback, "http://localhost:5555/callback", true},
		{loopback, "http://127.0.0.1:4242/callback", false},
		{loopback, "http://localhost:4242/other", false},
		{loopback, "http://localhost:4242/callback?x=1", false},
		{"https://app.example.com/cb", "https://app.example.com:8443/cb", false},
		{loopback, "http://%zz", false},
	} {
		if got := auth.RedirectMatches(c.registered, c.got); got != c.ok {
			t.Errorf("RedirectMatches(%q, %q) = %v", c.registered, c.got, got)
		}
	}
}

func TestRegisterClient(t *testing.T) {
	e, ctx := signInSetup(t), context.Background()
	c, err := e.a.RegisterClient(ctx, "  ", []string{loopback})
	testdb.Must(t, err)
	if c.Name != "MCP client" || c.ID == "" {
		t.Errorf("client: %+v", c)
	}
	got, err := e.a.Client(ctx, c.ID)
	testdb.Must(t, err)
	if got.Name != c.Name || len(got.RedirectURIs) != 1 {
		t.Errorf("read back: %+v", got)
	}
	_, err = e.a.Client(ctx, "not-a-uuid")
	oauthCode(t, err, "invalid_client")
	_, err = e.a.RegisterClient(ctx, strings.Repeat("n", 129), []string{loopback})
	oauthCode(t, err, "invalid_client_metadata")
	_, err = e.a.RegisterClient(ctx, "x", nil)
	oauthCode(t, err, "invalid_redirect_uri")
	_, err = e.a.RegisterClient(ctx, "x", make([]string, 9))
	oauthCode(t, err, "invalid_redirect_uri")
	_, err = e.a.RegisterClient(ctx, "x", []string{"http://example.com/cb"})
	oauthCode(t, err, "invalid_redirect_uri")

	// A client nobody approved within a day is deleted at the next
	// registration; an approved one stays.
	approved, err := e.a.RegisterClient(ctx, "approved", []string{loopback})
	testdb.Must(t, err)
	code, err := e.a.IssueCode(ctx, approved.ID, e.ana, loopback, auth.Challenge(verifier))
	testdb.Must(t, err)
	_, err = e.a.ExchangeCode(ctx, code, approved.ID, loopback, verifier)
	testdb.Must(t, err)
	e.exec(t, `UPDATE oauth_clients SET created_at = now() - interval '2 days'`)
	_, err = e.a.RegisterClient(ctx, "new", []string{loopback})
	testdb.Must(t, err)
	_, err = e.a.Client(ctx, c.ID)
	oauthCode(t, err, "invalid_client")
	if _, err := e.a.Client(ctx, approved.ID); err != nil {
		t.Errorf("an approved client was purged: %v", err)
	}
}

const verifier = "v3r1f13r-v3r1f13r-v3r1f13r-v3r1f13r-v3r1f13r"

func TestAuthorizationCode(t *testing.T) {
	e, ctx := signInSetup(t), context.Background()
	c, err := e.a.RegisterClient(ctx, "Claude Code", []string{loopback})
	testdb.Must(t, err)
	other, err := e.a.RegisterClient(ctx, "other", []string{loopback})
	testdb.Must(t, err)
	challenge := auth.Challenge(verifier)
	issue := func() string {
		t.Helper()
		code, err := e.a.IssueCode(ctx, c.ID, e.ana, loopback, challenge)
		testdb.Must(t, err)
		return code
	}

	code := issue()
	tok, err := e.a.ExchangeCode(ctx, code, c.ID, loopback, verifier)
	testdb.Must(t, err)
	if tok.ExpiresIn != 3600 || !strings.HasPrefix(tok.Access, "gk_") || tok.Refresh == tok.Access {
		t.Errorf("tokens: %+v", tok)
	}
	p, err := e.a.Verify(ctx, tok.Access)
	testdb.Must(t, err)
	if p.KeyName != "Claude Code" || p.UserID != e.ana {
		t.Errorf("access token principal: %+v", p)
	}
	_, err = e.a.Verify(ctx, tok.Refresh)
	unauthorized(t, "refresh token as bearer", err)
	_, err = e.a.ExchangeCode(ctx, code, c.ID, loopback, verifier)
	oauthCode(t, err, "invalid_grant") // used

	for name, try := range map[string]func(code string) error{
		"other client": func(code string) error {
			_, err := e.a.ExchangeCode(ctx, code, other.ID, loopback, verifier)
			return err
		},
		"other redirect": func(code string) error {
			_, err := e.a.ExchangeCode(ctx, code, c.ID, "http://localhost:4242/other", verifier)
			return err
		},
		"wrong verifier": func(code string) error {
			_, err := e.a.ExchangeCode(ctx, code, c.ID, loopback, strings.Repeat("w", 43))
			return err
		},
		"short verifier": func(code string) error {
			_, err := e.a.ExchangeCode(ctx, code, c.ID, loopback, "short")
			return err
		},
		"expired": func(code string) error {
			e.exec(t, `UPDATE oauth_codes SET expires_at = now() - interval '1 second'`)
			_, err := e.a.ExchangeCode(ctx, code, c.ID, loopback, verifier)
			return err
		},
	} {
		code := issue()
		oauthCode(t, try(code), "invalid_grant")
		// A failed attempt spends the code.
		_, err := e.a.ExchangeCode(ctx, code, c.ID, loopback, verifier)
		oauthCode(t, err, "invalid_grant")
		_ = name
	}

	// Approving the same client again replaces the earlier credential.
	again, err := e.a.ExchangeCode(ctx, issue(), c.ID, loopback, verifier)
	testdb.Must(t, err)
	_, err = e.a.Verify(ctx, tok.Access)
	unauthorized(t, "replaced credential", err)
	if _, err := e.a.Verify(ctx, again.Access); err != nil {
		t.Errorf("the new credential: %v", err)
	}
}

func TestRefresh(t *testing.T) {
	e, ctx := signInSetup(t), context.Background()
	c, err := e.a.RegisterClient(ctx, "Claude Code", []string{loopback})
	testdb.Must(t, err)
	other, err := e.a.RegisterClient(ctx, "other", []string{loopback})
	testdb.Must(t, err)
	approve := func() *auth.Tokens {
		t.Helper()
		code, err := e.a.IssueCode(ctx, c.ID, e.ana, loopback, auth.Challenge(verifier))
		testdb.Must(t, err)
		tok, err := e.a.ExchangeCode(ctx, code, c.ID, loopback, verifier)
		testdb.Must(t, err)
		return tok
	}

	first := approve()
	second, err := e.a.Refresh(ctx, first.Refresh, c.ID)
	testdb.Must(t, err)
	if _, err := e.a.Verify(ctx, second.Access); err != nil {
		t.Errorf("rotated access token: %v", err)
	}
	_, err = e.a.Refresh(ctx, second.Refresh, other.ID)
	oauthCode(t, err, "invalid_grant")
	_, err = e.a.Refresh(ctx, "gk_unknown", c.ID)
	oauthCode(t, err, "invalid_grant")

	// Presenting a used refresh token revokes the credential.
	_, err = e.a.Refresh(ctx, first.Refresh, c.ID)
	oauthCode(t, err, "invalid_grant")
	_, err = e.a.Verify(ctx, second.Access)
	unauthorized(t, "after reuse", err)
	_, err = e.a.Refresh(ctx, second.Refresh, c.ID)
	oauthCode(t, err, "invalid_grant") // revoked

	// An expired refresh token is refused.
	third := approve()
	e.exec(t, `UPDATE oauth_tokens SET expires_at = now() - interval '1 second' WHERE kind = 'refresh'`)
	_, err = e.a.Refresh(ctx, third.Refresh, c.ID)
	oauthCode(t, err, "invalid_grant")

	// Revoking a token ends its credential; an unknown token is no error.
	fourth := approve()
	testdb.Must(t, e.a.RevokeToken(ctx, "gk_unknown"))
	testdb.Must(t, e.a.RevokeToken(ctx, fourth.Refresh))
	_, err = e.a.Verify(ctx, fourth.Access)
	unauthorized(t, "revoked by token", err)
}

func TestFlows(t *testing.T) {
	e, ctx := signInSetup(t), context.Background()
	req := json.RawMessage(`{"client_id":"c"}`)
	state, browser, err := e.a.StartFlow(ctx, auth.Flow{Provider: "google", Verifier: "v", Nonce: "n",
		Purpose: "oauth", Request: req})
	testdb.Must(t, err)
	_, err = e.a.FinishFlow(ctx, state, "gk_another-browser")
	unauthorized(t, "another browser", err)
	_, err = e.a.FinishFlow(ctx, state, browser)
	unauthorized(t, "a finished flow", err) // the failed attempt spent it

	state, browser, err = e.a.StartFlow(ctx, auth.Flow{Provider: "github", Verifier: "v", Nonce: "n",
		Purpose: "app"})
	testdb.Must(t, err)
	f, err := e.a.FinishFlow(ctx, state, browser)
	testdb.Must(t, err)
	if f.Provider != "github" || f.Purpose != "app" || f.Verifier != "v" || f.Nonce != "n" || f.Request != nil {
		t.Errorf("flow: %+v", f)
	}

	state, browser, err = e.a.StartFlow(ctx, auth.Flow{Provider: "google", Verifier: "v", Nonce: "n",
		Purpose: "oauth", Request: req})
	testdb.Must(t, err)
	e.exec(t, `UPDATE sign_ins SET expires_at = now() - interval '1 second'`)
	_, err = e.a.FinishFlow(ctx, state, browser)
	unauthorized(t, "expired flow", err)

	if s := auth.NewSecret(); len(s) != 43 || s == auth.NewSecret() {
		t.Errorf("NewSecret: %q", s)
	}
}

func TestSignInDatabaseFailures(t *testing.T) {
	e := signInSetup(t)
	bg := context.Background()
	key, _, err := e.a.CreateUserKey(bg, "ana", "laptop")
	testdb.Must(t, err)
	c, err := e.a.RegisterClient(bg, "client", []string{loopback})
	testdb.Must(t, err)
	approve := func() *auth.Tokens {
		code, err := e.a.IssueCode(bg, c.ID, e.ana, loopback, auth.Challenge(verifier))
		testdb.Must(t, err)
		tok, err := e.a.ExchangeCode(bg, code, c.ID, loopback, verifier)
		testdb.Must(t, err)
		return tok
	}
	for name, op := range map[string]func(ctx context.Context) error{
		"open session": func(ctx context.Context) error { _, err := e.a.OpenSession(ctx, key.ID); return err },
		"sign in": func(ctx context.Context) error {
			e.exec(t, `DELETE FROM api_keys WHERE kind = 'web'`)
			_, err := e.a.SignIn(ctx, e.ana)
			return err
		},
		"close session": func(ctx context.Context) error {
			s, err := e.a.SignIn(bg, e.ana)
			testdb.Must(t, err)
			return e.a.CloseSession(ctx, s)
		},
		"verify session": func(ctx context.Context) error {
			s, err := e.a.SignIn(bg, e.ana)
			testdb.Must(t, err)
			_, err = e.a.VerifySession(ctx, s)
			return err
		},
		"register": func(ctx context.Context) error {
			_, err := e.a.RegisterClient(ctx, "x", []string{loopback})
			return err
		},
		"client":     func(ctx context.Context) error { _, err := e.a.Client(ctx, c.ID); return err },
		"issue code": func(ctx context.Context) error { _, err := e.a.IssueCode(ctx, c.ID, e.ana, loopback, "x"); return err },
		"exchange": func(ctx context.Context) error {
			approve() // so the next approval replaces a credential
			code, err := e.a.IssueCode(bg, c.ID, e.ana, loopback, auth.Challenge(verifier))
			testdb.Must(t, err)
			_, err = e.a.ExchangeCode(ctx, code, c.ID, loopback, verifier)
			return err
		},
		"refresh": func(ctx context.Context) error {
			_, err := e.a.Refresh(ctx, approve().Refresh, c.ID)
			return err
		},
		"refresh reuse": func(ctx context.Context) error {
			tok := approve()
			_, err := e.a.Refresh(bg, tok.Refresh, c.ID)
			testdb.Must(t, err)
			_, err = e.a.Refresh(ctx, tok.Refresh, c.ID)
			if _, ok := errors.AsType[*auth.OAuthError](err); ok {
				return nil // the clean run: reuse is refused
			}
			return err
		},
		"revoke token": func(ctx context.Context) error { return e.a.RevokeToken(ctx, approve().Access) },
		"start flow": func(ctx context.Context) error {
			_, _, err := e.a.StartFlow(ctx, auth.Flow{Provider: "google", Purpose: "app"})
			return err
		},
		"finish flow": func(ctx context.Context) error {
			s, b, err := e.a.StartFlow(bg, auth.Flow{Provider: "google", Purpose: "app"})
			testdb.Must(t, err)
			_, err = e.a.FinishFlow(ctx, s, b)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) { testdb.Sweep(t, op) })
	}
}
