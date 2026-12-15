package api

// ginkgo as the OAuth 2.1 authorization server for its own /mcp, so MCP
// clients sign in through the browser instead of holding an API key
// (docs/design/sign-in.md §4). Served only when a provider is configured.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
)

const oauthBody = 16 << 10

// resourceMetadataURL is where /mcp's 401 points clients.
func (s *Server) resourceMetadataURL() string {
	return s.PublicURL + "/.well-known/oauth-protected-resource/mcp"
}

func (s *Server) oauthHandler() http.Handler {
	mux := http.NewServeMux()
	resource := func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, &oauthex.ProtectedResourceMetadata{
			Resource: s.PublicURL + "/mcp", AuthorizationServers: []string{s.PublicURL},
			BearerMethodsSupported: []string{"header"}, ResourceName: "ginkgo",
		})
	}
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", resource)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", resource)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, &oauthex.AuthServerMeta{
			Issuer:                                     s.PublicURL,
			AuthorizationEndpoint:                      s.PublicURL + "/oauth/authorize",
			TokenEndpoint:                              s.PublicURL + "/oauth/token",
			RegistrationEndpoint:                       s.PublicURL + "/oauth/register",
			RevocationEndpoint:                         s.PublicURL + "/oauth/revoke",
			ResponseTypesSupported:                     []string{"code"},
			GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
			TokenEndpointAuthMethodsSupported:          []string{"none"},
			CodeChallengeMethodsSupported:              []string{"S256"},
			AuthorizationResponseIssParameterSupported: true,
		})
	})
	mux.HandleFunc("POST /oauth/register", s.register)
	mux.Handle("GET /oauth/authorize", hardened(http.HandlerFunc(s.authorize)))
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.HandleFunc("POST /oauth/revoke", s.revoke)
	return mux
}

// writeOAuth answers in the RFC 6749 error form; an error that isn't an
// OAuthError is internal.
func (s *Server) writeOAuth(w http.ResponseWriter, err error) {
	w.Header().Set("Cache-Control", "no-store")
	if e, ok := errors.AsType[*auth.OAuthError](err); ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": e.Code, "error_description": e.Description})
		return
	}
	s.Log.Error("oauth request failed", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
}

// register is dynamic client registration (RFC 7591), for public clients.
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, oauthBody)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		s.writeOAuth(w, &auth.OAuthError{Code: "invalid_client_metadata", Description: "send JSON client metadata"})
		return
	}
	if in.AuthMethod != "" && in.AuthMethod != "none" {
		s.writeOAuth(w, &auth.OAuthError{Code: "invalid_client_metadata",
			Description: "only public clients (token_endpoint_auth_method none) may register"})
		return
	}
	c, err := s.Auth.RegisterClient(r.Context(), in.Name, in.RedirectURIs)
	if err != nil {
		s.writeOAuth(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": c.ID, "client_name": c.Name, "redirect_uris": c.RedirectURIs,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"},
	})
}

// authzRequest is an authorization request that passed every check, kept
// while the browser signs in.
type authzRequest struct {
	ClientID    string `json:"client_id"`
	RedirectURI string `json:"redirect_uri"`
	Challenge   string `json:"code_challenge"`
	State       string `json:"state,omitempty"`
	Client      string `json:"client_name"` // for the approval page
}

// pendingConsent is a signed-in user's authorization request, kept until
// they answer the approval page.
type pendingConsent struct {
	Request authzRequest `json:"request"`
	UserID  string       `json:"user_id"`
}

// authorize shows which program asks for access, with a sign-in button per
// provider; signing in approves it.
func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req, ok := s.authorizeRequest(w, r, q)
	if !ok {
		return
	}
	u, _ := url.Parse(req.RedirectURI) // registered, so it parses
	var buttons []button
	for _, p := range s.Providers {
		buttons = append(buttons, button{Name: p.Name, Title: p.Title, URL: startURL(p, q)})
	}
	s.render(w, http.StatusOK, "consent", map[string]any{"Client": req.Client, "Host": u.Host, "Providers": buttons})
}

// authorizeRequest checks an authorization request. A bad client or redirect
// URI is shown to the user, never followed; any other problem is sent back
// to the client. It reports false once it has answered.
func (s *Server) authorizeRequest(w http.ResponseWriter, r *http.Request, q url.Values) (*authzRequest, bool) {
	c, err := s.Auth.Client(r.Context(), q.Get("client_id"))
	if err != nil {
		if _, ok := errors.AsType[*auth.OAuthError](err); !ok {
			s.failed(w, err)
			return nil, false
		}
		s.message(w, http.StatusBadRequest, "Unknown program",
			"The program that sent you here is not registered with this server. Try connecting it again.", "")
		return nil, false
	}
	req := &authzRequest{ClientID: c.ID, RedirectURI: q.Get("redirect_uri"), Challenge: q.Get("code_challenge"),
		State: q.Get("state"), Client: c.Name}
	registered := false
	for _, u := range c.RedirectURIs {
		registered = registered || auth.RedirectMatches(u, req.RedirectURI)
	}
	if !registered {
		s.message(w, http.StatusBadRequest, "Unknown return address",
			"The program asked to return to an address it did not register.", "")
		return nil, false
	}
	refuse := func(code, desc string) (*authzRequest, bool) {
		s.redirectBack(w, r, req, url.Values{"error": {code}, "error_description": {desc}})
		return nil, false
	}
	switch res := q.Get("resource"); {
	case q.Get("response_type") != "code":
		return refuse("unsupported_response_type", "only response_type=code is supported")
	case q.Get("code_challenge_method") != "S256" || !validChallenge(req.Challenge):
		return refuse("invalid_request", "PKCE with code_challenge_method=S256 is required")
	case res != "" && res != s.PublicURL+"/mcp" && res != s.PublicURL:
		return refuse("invalid_target", "this server grants access only to "+s.PublicURL+"/mcp")
	}
	return req, true
}

func validChallenge(c string) bool {
	_, err := base64.RawURLEncoding.DecodeString(c)
	return len(c) == 43 && err == nil
}

// askConsent follows a sign-in that came from /oauth/authorize: signing in
// says who the user is, not that they want this client, so they are asked.
// The answer is bound to a new flow, kept for this browser.
func (s *Server) askConsent(w http.ResponseWriter, r *http.Request, f *auth.Flow, u *store.SignedIn) {
	c := pendingConsent{UserID: u.UserID}
	json.Unmarshal(f.Request, &c.Request) //nolint:errcheck // written by startSignIn
	pending, _ := json.Marshal(c)         // a struct of strings always encodes
	state, browser, err := s.Auth.StartFlow(r.Context(), auth.Flow{Provider: f.Provider, Verifier: "-", Nonce: "-",
		Purpose: "consent", Request: pending})
	if err != nil {
		s.failed(w, err)
		return
	}
	setFlowCookie(w, r, browser, 600)
	back, _ := url.Parse(c.Request.RedirectURI) // registered, so it parses
	s.render(w, http.StatusOK, "approve", map[string]string{"Handle": u.Handle, "Client": c.Request.Client,
		"Host": back.Host, "State": state})
}

// approve gives the client the user allowed a one-time code.
func (s *Server) approve(w http.ResponseWriter, r *http.Request, req *authzRequest, userID string) {
	code, err := s.Auth.IssueCode(r.Context(), req.ClientID, userID, req.RedirectURI, req.Challenge)
	if err != nil {
		s.failed(w, err)
		return
	}
	s.redirectBack(w, r, req, url.Values{"code": {code}})
}

// redirectBack sends the browser to the client with state and iss added.
func (s *Server) redirectBack(w http.ResponseWriter, r *http.Request, req *authzRequest, params url.Values) {
	u, _ := url.Parse(req.RedirectURI) // registered, so it parses
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	if req.State != "" {
		q.Set("state", req.State)
	}
	q.Set("iss", s.PublicURL)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// token is the token endpoint: a code or a refresh token for new tokens.
func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, oauthBody)
	if err := r.ParseForm(); err != nil {
		s.writeOAuth(w, &auth.OAuthError{Code: "invalid_request", Description: "send a form-encoded body"})
		return
	}
	f := r.PostForm
	var (
		t   *auth.Tokens
		err error
	)
	switch f.Get("grant_type") {
	case "authorization_code":
		t, err = s.Auth.ExchangeCode(r.Context(), f.Get("code"), f.Get("client_id"), f.Get("redirect_uri"),
			f.Get("code_verifier"))
	case "refresh_token":
		t, err = s.Auth.Refresh(r.Context(), f.Get("refresh_token"), f.Get("client_id"))
	default:
		err = &auth.OAuthError{Code: "unsupported_grant_type", Description: "use authorization_code or refresh_token"}
	}
	if err != nil {
		s.writeOAuth(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": t.Access, "token_type": "Bearer", "expires_in": t.ExpiresIn, "refresh_token": t.Refresh,
	})
}

// revoke ends the access a token grants (RFC 7009); it always answers 200.
func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, oauthBody)
	if err := r.ParseForm(); err != nil {
		s.writeOAuth(w, &auth.OAuthError{Code: "invalid_request", Description: "send a form-encoded body"})
		return
	}
	if err := s.Auth.RevokeToken(r.Context(), r.PostForm.Get("token")); err != nil {
		s.writeOAuth(w, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}
