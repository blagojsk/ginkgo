package api

// Signing in with an identity provider, for /app, /admin and MCP clients
// (docs/design/sign-in.md). Served only when a provider is configured.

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
<div class="providers">{{range .Providers}}<a class="btn btn-provider" href="{{.URL}}">
{{- if eq .Name "google"}}{{template "logo-google"}}{{else if eq .Name "github"}}{{template "logo-github"}}{{end -}}
<span>Continue with {{.Title}}</span></a>{{end}}</div>{{template "foot"}}{{end}}
{{define "logo-google"}}<svg viewBox="0 0 48 48" aria-hidden="true"><path fill="#EA4335" d="M24 9.5c3.54 0 6.71 1.22 9.21 3.6l6.85-6.85C35.9 2.38 30.47 0 24 0 14.62 0 6.51 5.38 2.56 13.22l7.98 6.19C12.43 13.72 17.74 9.5 24 9.5z"/><path fill="#4285F4" d="M46.98 24.55c0-1.57-.15-3.09-.38-4.55H24v9.02h12.94c-.58 2.96-2.26 5.48-4.78 7.18l7.73 6c4.51-4.18 7.09-10.36 7.09-17.65z"/><path fill="#FBBC05" d="M10.53 28.59c-.48-1.45-.76-2.99-.76-4.59s.27-3.14.76-4.59l-7.98-6.19C.92 16.46 0 20.12 0 24c0 3.88.92 7.54 2.56 10.78l7.97-6.19z"/><path fill="#34A853" d="M24 48c6.48 0 11.93-2.13 15.89-5.81l-7.73-6c-2.15 1.45-4.92 2.3-8.16 2.3-6.26 0-11.57-4.22-13.47-9.91l-7.98 6.19C6.51 42.62 14.62 48 24 48z"/></svg>{{end}}
{{define "logo-github"}}<svg viewBox="0 0 16 16" aria-hidden="true"><path fill="currentColor" d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.013 8.013 0 0016 8c0-4.42-3.58-8-8-8z"/></svg>{{end}}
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

type button struct{ Name, Title, URL string }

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

func (s *Server) provider(name string) *auth.Provider {
	for _, p := range s.Providers {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// knownProvider is the provider the path names, or nil after answering 404.
func (s *Server) knownProvider(w http.ResponseWriter, r *http.Request) *auth.Provider {
	p := s.provider(r.PathValue("provider"))
	if p == nil {
		s.message(w, http.StatusNotFound, "Unknown sign-in", "This server does not offer that sign-in.", "")
	}
	return p
}

func (s *Server) callbackURL(p *auth.Provider) string {
	return s.PublicURL + "/auth/" + p.Name + "/callback"
}

// signInHandler serves /auth: the providers on offer, and each provider's
// start and callback.
func (s *Server) signInHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/providers", func(w http.ResponseWriter, r *http.Request) {
		list := []map[string]string{}
		for _, p := range s.Providers {
			list = append(list, map[string]string{"name": p.Name, "title": p.Title})
		}
		writeJSON(w, http.StatusOK, map[string]any{"providers": list})
	})
	mux.HandleFunc("GET /auth/{provider}/start", s.startSignIn)
	mux.HandleFunc("GET /auth/{provider}/callback", s.finishSignIn)
	mux.HandleFunc("POST /auth/consent", s.consent)
	return hardened(mux)
}

// startSignIn sends the browser to the provider. "to" says where it goes
// afterwards: app, admin, or (with an authorization request) an MCP client.
func (s *Server) startSignIn(w http.ResponseWriter, r *http.Request) {
	p := s.knownProvider(w, r)
	if p == nil {
		return
	}
	f := auth.Flow{Provider: p.Name, Verifier: auth.NewSecret(), Nonce: auth.NewSecret()}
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
	ready, err := p.Ready(r.Context())
	if err != nil {
		s.notConfirmed(w, p, &f, err)
		return
	}
	state, browser, err := s.Auth.StartFlow(r.Context(), f)
	if err != nil {
		s.failed(w, err)
		return
	}
	setFlowCookie(w, r, browser, 600)
	http.Redirect(w, r, ready.AuthCodeURL(s.callbackURL(p), state, f.Verifier, f.Nonce), http.StatusFound)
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
	p := s.knownProvider(w, r)
	if p == nil {
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	setFlowCookie(w, r, "", -1)
	f, err := s.Auth.FinishFlow(ctx, q.Get("state"), cookieValue(r, signInCookie))
	if err == nil && (f.Provider != p.Name || f.Purpose == "consent") {
		err = apperr.New(apperr.Unauthorized, "the sign-in came back from another provider", nil)
	}
	if err != nil {
		s.failed(w, err)
		return
	}
	if e := q.Get("error"); e != "" {
		s.message(w, http.StatusUnauthorized, "Sign-in cancelled", "The provider said: "+e+".", backFor(f))
		return
	}
	id, err := p.Exchange(ctx, q.Get("code"), f.Verifier, s.callbackURL(p), f.Nonce)
	if err != nil {
		s.notConfirmed(w, p, f, err)
		return
	}
	u, err := s.Store.ResolveIdentity(ctx, id.Provider, id.Subject, id.Hint)
	if err != nil {
		if id.Hint == "" { // the answer is only "not linked"; the operator needs the reason
			s.Log.Warn("sign-in without a verified email matched no link", "provider", p.Name)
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
func (s *Server) notConfirmed(w http.ResponseWriter, p *auth.Provider, f *auth.Flow, err error) {
	s.Log.Warn("sign-in refused", "provider", p.Name, "err", err)
	s.message(w, http.StatusBadGateway, "Sign-in failed", p.Title+" did not confirm who you are. Try again.",
		backFor(f))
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

// startURL is the sign-in link for one provider that resumes an
// authorization request.
func startURL(p *auth.Provider, q url.Values) string {
	return "/auth/" + p.Name + "/start?" + q.Encode()
}
