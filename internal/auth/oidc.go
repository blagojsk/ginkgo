package auth

// Signing in with an OpenID Connect provider (docs/design/sign-in.md §5): an
// authorization-code flow with PKCE, spoken with net/http. The endpoints come
// from the issuer's discovery document, read when someone signs in, so a
// provider that is down never stops the server.

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// OIDC is the provider's name in URLs, links and the database.
	OIDC = "oidc"
	// maxIssuerLen leaves room for the subject beside it in user_identities.
	maxIssuerLen  = 512
	maxSubjectLen = 255 // OIDC Core §2
	discoveryTTL  = time.Hour
	// requestTimeout bounds each request; a callback makes up to three, which must fit the server's write timeout.
	requestTimeout = 8 * time.Second
)

// Identity is who the provider says signed in.
type Identity struct {
	Subject string // the issuer, a space and its stable id for the account: an id is unique only within its issuer
	Email   string // lowercased; "" unless verified
}

// Provider is the identity provider ginkgo signs users in with.
type Provider struct {
	Issuer       string
	Title        string // shown on the sign-in button
	ClientID     string
	ClientSecret string
	// TrustEmail takes an email as verified when the ID token doesn't say
	// whether it is: the operator vouches that the provider verifies them all.
	TrustEmail bool
	Now        func() time.Time

	http    *http.Client
	mu      sync.Mutex
	found   *endpoints
	expires time.Time
}

// endpoints is what the issuer's discovery document said.
type endpoints struct {
	auth, token, keys string
	basicAuth         bool // the client secret goes in the Authorization header, not the form
}

// NewProvider returns the OpenID Connect provider at issuer.
func NewProvider(issuer, clientID, secret, title string) (*Provider, error) {
	if len(issuer) > maxIssuerLen || !ValidRedirectURI(issuer) || strings.Contains(issuer, "?") {
		return nil, errors.New("the issuer must be an https URL without a query")
	}
	return &Provider{
		Issuer: issuer, Title: title, ClientID: clientID, ClientSecret: secret, Now: time.Now,
		// A redirect could carry the client secret somewhere discovery never named.
		http: &http.Client{Timeout: requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

// ErrProvider means the provider refused or answered something ginkgo can't
// trust; the sign-in fails.
var ErrProvider = errors.New("sign-in provider refused")

func providerErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProvider, fmt.Sprintf(format, args...))
}

// endpoints returns the provider's endpoints, reading its discovery document
// if the last reading is too old. A failure is not remembered.
func (p *Provider) endpoints(ctx context.Context) (*endpoints, error) {
	p.mu.Lock()
	found, fresh := p.found, p.Now().Before(p.expires)
	p.mu.Unlock()
	if fresh {
		return found, nil
	}
	found, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.found, p.expires = found, p.Now().Add(discoveryTTL)
	p.mu.Unlock()
	return found, nil
}

func (p *Provider) discover(ctx context.Context) (*endpoints, error) {
	var doc struct {
		Issuer      string   `json:"issuer"`
		AuthURL     string   `json:"authorization_endpoint"`
		TokenURL    string   `json:"token_endpoint"`
		KeysURL     string   `json:"jwks_uri"`
		AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	}
	// OIDC Discovery §4: appended to the issuer's path, not put at the root.
	if err := p.get(ctx, strings.TrimSuffix(p.Issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
		return nil, err
	}
	if doc.Issuer != p.Issuer {
		return nil, providerErr("discovery document of %q names the issuer %q", p.Issuer, doc.Issuer)
	}
	for _, u := range []string{doc.AuthURL, doc.TokenURL, doc.KeysURL} {
		if !ValidRedirectURI(u) {
			return nil, providerErr("discovery document names the endpoint %q, which is not an https URL", u)
		}
	}
	return &endpoints{auth: doc.AuthURL, token: doc.TokenURL, keys: doc.KeysURL,
		// client_secret_basic is what a provider that names no method expects.
		basicAuth: !slices.Contains(doc.AuthMethods, "client_secret_post")}, nil
}

// AuthCodeURL is where to send the browser to sign in.
func (p *Provider) AuthCodeURL(ctx context.Context, redirectURI, state, verifier, nonce string) (string, error) {
	e, err := p.endpoints(ctx)
	if err != nil {
		return "", err
	}
	q := url.Values{
		"client_id": {p.ClientID}, "redirect_uri": {redirectURI}, "response_type": {"code"}, "state": {state},
		"code_challenge": {Challenge(verifier)}, "code_challenge_method": {"S256"},
		"scope": {"openid email"}, "nonce": {nonce},
	}
	sep := "?"
	if strings.Contains(e.auth, "?") {
		sep = "&"
	}
	return e.auth + sep + q.Encode(), nil
}

// Exchange trades the code the browser brought back for the identity.
func (p *Provider) Exchange(ctx context.Context, code, verifier, redirectURI, nonce string) (*Identity, error) {
	e, err := p.endpoints(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirectURI},
		"code_verifier": {verifier}}
	if !e.basicAuth {
		form.Set("client_id", p.ClientID)
		form.Set("client_secret", p.ClientSecret)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.token, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if e.basicAuth { // RFC 6749 §2.3.1: both parts form-encoded first
		req.SetBasicAuth(url.QueryEscape(p.ClientID), url.QueryEscape(p.ClientSecret))
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := p.do(req, &tok); err != nil {
		return nil, err
	}
	return p.verify(ctx, e, tok.IDToken, nonce)
}

// verify checks an ID token (OIDC Core §3.1.3.7) and reads who it names.
func (p *Provider) verify(ctx context.Context, e *endpoints, idToken, nonce string) (*Identity, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) != 3 {
		return nil, providerErr("no ID token")
	}
	if err := p.checkSignature(ctx, e, parts[0], parts[1], parts[2]); err != nil {
		return nil, err
	}
	var c struct {
		Iss           string   `json:"iss"`
		Aud           audience `json:"aud"`
		Azp           string   `json:"azp"`
		Exp           int64    `json:"exp"`
		Nonce         string   `json:"nonce"`
		Sub           string   `json:"sub"`
		Email         string   `json:"email"`
		EmailVerified *bool    `json:"email_verified"`
	}
	if err := decodePart(parts[1], &c); err != nil {
		return nil, err
	}
	switch {
	case c.Iss != p.Issuer:
		return nil, providerErr("ID token from %q", c.Iss)
	case !slices.Contains(c.Aud, p.ClientID), len(c.Aud) > 1 && c.Azp != p.ClientID:
		return nil, providerErr("ID token for another client")
	case p.Now().Unix() >= c.Exp:
		return nil, providerErr("ID token expired")
	case c.Nonce != nonce:
		return nil, providerErr("ID token nonce mismatch")
	case c.Sub == "" || len(c.Sub) > maxSubjectLen:
		return nil, providerErr("ID token without a usable subject")
	}
	id := &Identity{Subject: c.Iss + " " + c.Sub}
	verified := p.TrustEmail // what the provider says, if it does, comes first
	if c.EmailVerified != nil {
		verified = *c.EmailVerified
	}
	if verified {
		id.Email = strings.ToLower(c.Email)
	}
	return id, nil
}

// checkSignature verifies an ID token against the provider's current keys.
// Only RS256 is accepted: every OpenID Connect provider supports it, and a
// fixed algorithm leaves the token no say in how it is checked.
func (p *Provider) checkSignature(ctx context.Context, e *endpoints, header, payload, signature string) error {
	var h struct {
		Alg  string          `json:"alg"`
		Kid  string          `json:"kid"`
		Crit json.RawMessage `json:"crit"`
	}
	if err := decodePart(header, &h); err != nil {
		return err
	}
	if h.Alg != "RS256" || h.Crit != nil {
		return providerErr("ID token signed with %q, or with extensions ginkgo doesn't know; it takes RS256", h.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return providerErr("ID token signature: %v", err)
	}
	var set struct {
		Keys []struct{ Kty, Use, Kid, N, E string }
	}
	if err := p.get(ctx, e.keys, &set); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(header + "." + payload))
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Use == "enc" || h.Kid != "" && k.Kid != h.Kid {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		exp, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(exp) > 4 {
			continue
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(exp).Int64())}
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil {
			return nil
		}
	}
	return providerErr("ID token not signed by a key of the provider")
}

// decodePart decodes one base64url JSON part of an ID token.
func decodePart(part string, out any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		return providerErr("ID token: %v", err)
	}
	return nil
}

// audience is an ID token's "aud": one client id, or a list of them.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(a))
}

func (p *Provider) get(ctx context.Context, u string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil) // u passed ValidRedirectURI, so it parses
	return p.do(req, out)
}

// do sends req and decodes a JSON answer of at most 1 MiB.
func (p *Provider) do(req *http.Request, out any) error {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ginkgo")
	resp, err := p.http.Do(req)
	if err != nil {
		return fmt.Errorf("sign-in provider: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("sign-in provider: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return providerErr("%s answered %d", req.URL.Host, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return providerErr("%s: %v", req.URL.Host, err)
	}
	return nil
}
