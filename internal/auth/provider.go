package auth

// Signing in with Google or GitHub (docs/design/sign-in.md §5). Each provider
// is an OAuth authorization-code flow with PKCE, spoken with net/http.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Identity is who a provider says signed in.
type Identity struct {
	Provider string
	Subject  string // the provider's stable id for the account
	Hint     string // verified email (Google) or login (GitHub), lowercased; "" if unverified
}

// Provider is an identity provider ginkgo signs users in with.
type Provider struct {
	Name         string // google | github
	Title        string // shown on the sign-in button
	ClientID     string
	ClientSecret string
	AuthURL      string
	TokenURL     string
	UserURL      string   // GitHub: the API that names the user
	Issuers      []string // Google: accepted ID token issuers
	Scope        string
	HTTP         *http.Client
	Now          func() time.Time
}

// Google signs in with a Google account.
func Google(clientID, secret string) *Provider {
	return &Provider{
		Name: "google", Title: "Google", ClientID: clientID, ClientSecret: secret,
		AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL: "https://oauth2.googleapis.com/token",
		Issuers:  []string{"https://accounts.google.com", "accounts.google.com"},
		Scope:    "openid email",
	}
}

// GitHub signs in with a GitHub account.
func GitHub(clientID, secret string) *Provider {
	return &Provider{
		Name: "github", Title: "GitHub", ClientID: clientID, ClientSecret: secret,
		AuthURL:  "https://github.com/login/oauth/authorize",
		TokenURL: "https://github.com/login/oauth/access_token",
		UserURL:  "https://api.github.com/user",
	}
}

// AuthCodeURL is where to send the browser to sign in.
func (p *Provider) AuthCodeURL(redirectURI, state, verifier, nonce string) string {
	q := url.Values{
		"client_id": {p.ClientID}, "redirect_uri": {redirectURI}, "response_type": {"code"}, "state": {state},
		"code_challenge": {Challenge(verifier)}, "code_challenge_method": {"S256"},
	}
	if p.Scope != "" {
		q.Set("scope", p.Scope)
	}
	if len(p.Issuers) > 0 {
		q.Set("nonce", nonce)
	}
	return p.AuthURL + "?" + q.Encode()
}

// ErrProvider means the provider refused or answered something ginkgo can't
// trust; the sign-in fails.
var ErrProvider = errors.New("sign-in provider refused")

func providerErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProvider, fmt.Sprintf(format, args...))
}

// Exchange trades the code the browser brought back for the identity.
func (p *Provider) Exchange(ctx context.Context, code, verifier, redirectURI, nonce string) (*Identity, error) {
	var tok struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
		Error       string `json:"error"`
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"client_id": {p.ClientID}, "client_secret": {p.ClientSecret}, "code_verifier": {verifier},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := p.do(req, &tok); err != nil {
		return nil, err
	}
	if tok.Error != "" {
		return nil, providerErr("token: %s", tok.Error)
	}
	if len(p.Issuers) > 0 {
		return p.fromIDToken(tok.IDToken, nonce)
	}
	return p.fromUserAPI(ctx, tok.AccessToken)
}

// fromIDToken reads Google's ID token. It came straight from the token
// endpoint over TLS, which OIDC Core §3.1.3.7 accepts in place of checking the
// signature; the claims are still checked.
func (p *Provider) fromIDToken(idToken, nonce string) (*Identity, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil, providerErr("no ID token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, providerErr("ID token: %v", err)
	}
	var c struct {
		Iss           string `json:"iss"`
		Aud           string `json:"aud"`
		Exp           int64  `json:"exp"`
		Nonce         string `json:"nonce"`
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, providerErr("ID token: %v", err)
	}
	switch {
	case !slices.Contains(p.Issuers, c.Iss):
		return nil, providerErr("ID token from %q", c.Iss)
	case c.Aud != p.ClientID:
		return nil, providerErr("ID token for another client")
	case p.now().Unix() >= c.Exp:
		return nil, providerErr("ID token expired")
	case c.Nonce != nonce:
		return nil, providerErr("ID token nonce mismatch")
	case c.Sub == "":
		return nil, providerErr("ID token without a subject")
	}
	id := &Identity{Provider: p.Name, Subject: c.Sub}
	if c.EmailVerified {
		id.Hint = strings.ToLower(c.Email)
	}
	return id, nil
}

// fromUserAPI asks GitHub who the token belongs to.
func (p *Provider) fromUserAPI(ctx context.Context, token string) (*Identity, error) {
	if token == "" {
		return nil, providerErr("no access token")
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, p.UserURL, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := p.do(req, &u); err != nil {
		return nil, err
	}
	if u.ID == 0 || u.Login == "" {
		return nil, providerErr("user without an id")
	}
	return &Identity{Provider: p.Name, Subject: strconv.FormatInt(u.ID, 10), Hint: strings.ToLower(u.Login)}, nil
}

// do sends req and decodes a JSON answer of at most 1 MiB.
func (p *Provider) do(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ginkgo")
	c := p.HTTP
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", p.Name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", p.Name, err)
	}
	if resp.StatusCode/100 != 2 {
		return providerErr("%s answered %d", req.URL.Host, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return providerErr("%s: %v", req.URL.Host, err)
	}
	return nil
}

func (p *Provider) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}
