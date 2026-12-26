package auth

// Signing in with any OpenID Connect provider (docs/design/sign-in.md §5).
// Its endpoints come from the issuer's discovery document, read when someone
// signs in, so a provider that is down never stops the server.

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// OIDCName is the provider's name in URLs, links and the database.
	OIDCName = "oidc"
	// maxIssuerLen leaves room for the subject beside it in user_identities.
	maxIssuerLen = 512
	discoveryTTL = time.Hour
	// oidcTimeout bounds each request; a callback makes up to three, which must fit the server's write timeout.
	oidcTimeout = 8 * time.Second
)

// discovery holds what the issuer's discovery document said, for a while.
type discovery struct {
	mu      sync.Mutex
	ready   *Provider // the provider with its endpoints filled in
	expires time.Time
}

// OIDC signs in with the OpenID Connect provider at issuer. Set trustEmail
// only if every email that provider sends is verified: it then accepts an ID
// token that doesn't say whether the email is.
func OIDC(issuer, clientID, secret, title string, trustEmail bool) (*Provider, error) {
	if len(issuer) > maxIssuerLen || !ValidRedirectURI(issuer) || strings.Contains(issuer, "?") {
		return nil, errors.New("the issuer must be an https URL without a query")
	}
	return &Provider{
		Name: OIDCName, Title: title, ClientID: clientID, ClientSecret: secret,
		Issuers: []string{issuer}, Scope: "openid email", TrustEmail: trustEmail, discovered: &discovery{},
		// A redirect could carry the client secret somewhere discovery never named.
		HTTP: &http.Client{Timeout: oidcTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}, nil
}

// Ready returns the provider with its endpoints known, reading the issuer's
// discovery document if need be. Google and GitHub are always ready.
func (p *Provider) Ready(ctx context.Context) (*Provider, error) {
	if p.discovered == nil {
		return p, nil
	}
	d := p.discovered
	d.mu.Lock()
	ready, fresh := d.ready, p.now().Before(d.expires)
	d.mu.Unlock()
	if fresh {
		return ready, nil
	}
	ready, err := p.discover(ctx)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.ready, d.expires = ready, p.now().Add(discoveryTTL)
	d.mu.Unlock()
	return ready, nil
}

func (p *Provider) discover(ctx context.Context) (*Provider, error) {
	issuer := p.Issuers[0]
	var doc struct {
		Issuer      string   `json:"issuer"`
		AuthURL     string   `json:"authorization_endpoint"`
		TokenURL    string   `json:"token_endpoint"`
		KeysURL     string   `json:"jwks_uri"`
		AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	}
	// OIDC Discovery §4: appended to the issuer's path, not put at the root.
	if err := p.get(ctx, strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", &doc); err != nil {
		return nil, err
	}
	if doc.Issuer != issuer {
		return nil, providerErr("discovery document of %q names the issuer %q", issuer, doc.Issuer)
	}
	for _, u := range []string{doc.AuthURL, doc.TokenURL, doc.KeysURL} {
		if !ValidRedirectURI(u) {
			return nil, providerErr("discovery document names the endpoint %q, which is not an https URL", u)
		}
	}
	ready := *p
	ready.discovered = nil
	ready.AuthURL, ready.TokenURL, ready.KeysURL = doc.AuthURL, doc.TokenURL, doc.KeysURL
	// client_secret_basic is what a provider that names no method expects.
	ready.BasicAuth = !slices.Contains(doc.AuthMethods, "client_secret_post")
	return &ready, nil
}

func (p *Provider) get(ctx context.Context, u string, out any) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil) // u passed ValidRedirectURI, so it parses
	return p.do(req, out)
}

// checkSignature verifies an ID token against the provider's current keys.
// Only RS256 is accepted: every OpenID Connect provider supports it, and a
// fixed algorithm leaves the token no say in how it is checked.
func (p *Provider) checkSignature(ctx context.Context, header, payload, signature string) error {
	var h struct {
		Alg  string          `json:"alg"`
		Kid  string          `json:"kid"`
		Crit json.RawMessage `json:"crit"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return providerErr("ID token header: %v", err)
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return providerErr("ID token header: %v", err)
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
	if err := p.get(ctx, p.KeysURL, &set); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(header + "." + payload))
	for _, k := range set.Keys {
		if k.Kty != "RSA" || k.Use == "enc" || h.Kid != "" && k.Kid != h.Kid {
			continue
		}
		n, errN := base64.RawURLEncoding.DecodeString(k.N)
		e, errE := base64.RawURLEncoding.DecodeString(k.E)
		if errN != nil || errE != nil || len(e) > 4 {
			continue
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil {
			return nil
		}
	}
	return providerErr("ID token not signed by a key of the provider")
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

// withQuery adds q to an endpoint, which may already have a query.
func withQuery(endpoint string, q url.Values) string {
	if strings.Contains(endpoint, "?") {
		return endpoint + "&" + q.Encode()
	}
	return endpoint + "?" + q.Encode()
}
