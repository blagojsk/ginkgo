package api

// Signing in with the identity provider, for /app, /admin and MCP clients
// (docs/design/sign-in.md). Served only when one is configured.

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
)

const signInCookie = "ginkgo_signin"

// pages are the few server-rendered pages: the sign-in page an MCP client
// sends the browser to, the approval asked once signed in, and messages when
// a sign-in fails. html/template escapes everything a client or provider
// supplied.
var pages = template.Must(template.New("").Parse(`
{{define "head"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>ginkgo · sign in</title><link rel="icon" href="/app/leaf.svg" type="image/svg+xml">
<link rel="stylesheet" href="/app/app.css"></head>
<body><main class="login"><div class="login-card">
<div class="brand brand-lg"><img src="/app/leaf.svg" alt="" width="36" height="36"><span>ginkgo</span></div>{{end}}
{{define "foot"}}</div></main></body></html>{{end}}
{{define "consent"}}{{template "head"}}
<p><strong>{{.Client}}</strong> wants to use your ginkgo memories as you: read them, and write new ones.</p>
<p class="muted small">Sign in first; you will then be asked to allow it.</p>
<div class="providers"><a class="btn btn-provider" href="{{.SignIn}}"><span>Continue with {{.Provider}}</span></a></div>
{{template "foot"}}{{end}}
{{define "approve"}}{{template "head"}}<p>Signed in as <strong>@{{.Handle}}</strong>.</p>
<p>Allow <strong>{{.Client}}</strong> to use your ginkgo memories as you: read them, and write new ones?</p>
<p class="muted small">If you allow it, your browser returns to {{.Host}}. Revoke it any time with your keys.</p>
<form method="post" action="/auth/consent"><input type="hidden" name="state" value="{{.State}}">
<div class="choice"><button class="btn" type="submit" name="decision" value="deny">Deny</button>
<button class="btn btn-primary" type="submit" name="decision" value="allow">Allow</button></div></form>
{{template "foot"}}{{end}}
{{define "message"}}{{template "head"}}<h2>{{.Title}}</h2><p class="muted">{{.Text}}</p>
{{if .Back}}<a class="btn btn-primary" href="{{.Back}}">Try again</a>{{end}}{{template "foot"}}{{end}}
`))

func (s *Server) render(w http.ResponseWriter, status int, page string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	pages.ExecuteTemplate(w, page, data) //nolint:errcheck // the client went away
}

func (s *Server) message(w http.ResponseWriter, status int, title, text, back string) {
	s.render(w, status, "message", map[string]string{"Title": title, "Text": sentence(text), "Back": back})
}

// sentence makes an error message read as one: "start again" becomes
// "Start again.".
func sentence(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.ContainsAny(s[len(s)-1:], ".!?") {
		s += "."
	}
	return s
}

func (s *Server) callbackURL() string { return s.PublicURL + "/auth/oidc/callback" }

// signInHandler serves /auth: the provider on offer, its start and callback,
// and the answer to an approval.
func (s *Server) signInHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/providers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"providers": []map[string]string{{"name": auth.OIDC, "title": s.Provider.Title}}})
	})
	mux.HandleFunc("GET /auth/oidc/start", s.startSignIn)
	mux.HandleFunc("GET /auth/oidc/callback", s.finishSignIn)
	mux.HandleFunc("POST /auth/consent", s.consent)
	return hardened(mux)
}

// startSignIn sends the browser to the provider. "to" says where it goes
// afterwards: app, admin, or (with an authorization request) an MCP client.
func (s *Server) startSignIn(w http.ResponseWriter, r *http.Request) {
	f := auth.Flow{Provider: auth.OIDC, Verifier: auth.NewSecret(), Nonce: auth.NewSecret()}
	q := r.URL.Query()
	switch to := q.Get("to"); to {
	case "app", "admin":
		f.Purpose = to
	default:
		req, ok := s.authorizeRequest(w, r, q)
		if !ok {
			return
		}
		f.Purpose = "oauth"
		f.Request, _ = json.Marshal(req) // a struct of strings always encodes
	}
	state, browser, err := s.Auth.StartFlow(r.Context(), f)
	if err != nil {
		s.failed(w, err)
		return
	}
	to, err := s.Provider.AuthCodeURL(r.Context(), s.callbackURL(), state, f.Verifier, f.Nonce)
	if err != nil {
		s.notConfirmed(w, &f, err)
		return
	}
	setFlowCookie(w, r, browser, 600)
	http.Redirect(w, r, to, http.StatusFound)
}

// setFlowCookie binds a sign-in to this browser; maxAge -1 deletes it.
func setFlowCookie(w http.ResponseWriter, r *http.Request, browser string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: signInCookie, Value: browser, Path: "/auth", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: secure(r), MaxAge: maxAge,
	})
}

// finishSignIn is where the provider sends the browser back.
func (s *Server) finishSignIn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	setFlowCookie(w, r, "", -1)
	f, err := s.Auth.FinishFlow(ctx, q.Get("state"), cookieValue(r, signInCookie))
	if err == nil && f.Purpose == "consent" {
		err = apperr.New(apperr.Unauthorized, "that is not a sign-in", nil)
	}
	if err != nil {
		s.failed(w, err)
		return
	}
	if e := q.Get("error"); e != "" {
		s.message(w, http.StatusUnauthorized, "Sign-in cancelled", "The provider said: "+e+".", backFor(f))
		return
	}
	id, err := s.Provider.Exchange(ctx, q.Get("code"), f.Verifier, s.callbackURL(), f.Nonce)
	if err != nil {
		s.notConfirmed(w, f, err)
		return
	}
	u, err := s.Store.ResolveIdentity(ctx, auth.OIDC, id.Subject, id.Email)
	if err != nil {
		if id.Email == "" { // the answer is only "not linked"; the operator needs the reason
			s.Log.Warn("sign-in without a verified email matched no link")
		}
		s.failed(w, err)
		return
	}
	switch f.Purpose {
	case "app":
		s.openSession(w, r, u.UserID, userCookie, "/app")
	case "admin":
		if !u.Operator {
			s.message(w, http.StatusForbidden, "Not an operator",
				"@"+u.Handle+" may not manage this server. Your own memories are at /app.", "/app/")
			return
		}
		s.openSession(w, r, u.UserID, sessionCookie, "/admin")
	default:
		s.askConsent(w, r, f, u)
	}
}

// consent is the user's answer on the approval page. The answer must come
// from this site (hardened refuses cross-origin posts) and from the browser
// that signed in, which holds the flow cookie.
func (s *Server) consent(w http.ResponseWriter, r *http.Request) {
	setFlowCookie(w, r, "", -1)
	f, err := s.Auth.FinishFlow(r.Context(), r.PostFormValue("state"), cookieValue(r, signInCookie))
	if err == nil && f.Purpose != "consent" {
		err = apperr.New(apperr.Unauthorized, "that is not an approval", nil)
	}
	if err != nil {
		s.failed(w, err)
		return
	}
	var c pendingConsent
	json.Unmarshal(f.Request, &c) //nolint:errcheck // written by askConsent
	if r.PostFormValue("decision") != "allow" {
		s.redirectBack(w, r, &c.Request, url.Values{"error": {"access_denied"},
			"error_description": {"the user did not allow access"}})
		return
	}
	s.approve(w, r, &c.Request, c.UserID)
}

// notConfirmed answers a sign-in the provider refused or couldn't be asked about.
func (s *Server) notConfirmed(w http.ResponseWriter, f *auth.Flow, err error) {
	s.Log.Warn("sign-in refused", "err", err)
	s.message(w, http.StatusBadGateway, "Sign-in failed",
		s.Provider.Title+" did not confirm who you are. Try again.", backFor(f))
}

func (s *Server) openSession(w http.ResponseWriter, r *http.Request, userID, cookie, path string) {
	token, err := s.Auth.SignIn(r.Context(), userID)
	if err != nil {
		s.failed(w, err)
		return
	}
	setSessionCookie(w, r, cookie, path, token)
	http.Redirect(w, r, path+"/", http.StatusFound)
}

// failed shows a sign-in error as a page; internal errors are logged.
func (s *Server) failed(w http.ResponseWriter, err error) {
	e := s.reportable(err)
	s.message(w, statusFor(e.Code), "Could not sign you in", e.Message, "/app/")
}

func backFor(f *auth.Flow) string {
	if f.Purpose == "admin" {
		return "/admin/"
	}
	return "/app/"
}

// secure reports whether the browser reached ginkgo over HTTPS, directly or
// through a proxy that says so.
func secure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}
