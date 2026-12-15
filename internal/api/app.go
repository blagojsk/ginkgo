package api

// The user's own view, at /app: a user signs in with Google or GitHub, or with
// one of their API keys, and browses every memory they can read, personal
// layers included. Either way they get a session token (auth.SessionTTL) in an
// HttpOnly, SameSite=Strict cookie; the database keeps only its hash, and each
// request resolves it again, so revoking the key or the browser sign-in ends
// the session at once. Reads go through the same /v1 handlers an agent calls
// (and so through store.readable/reachable), mounted read-only under
// /app/api/v1. The cookie does nothing on /v1, /mcp or /admin.

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"time"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

//go:embed app
var appFiles embed.FS

const userCookie = "ginkgo_user"

var errNotSignedIn = apperr.New(apperr.Unauthorized, "not signed in", nil)

func (s *Server) appHandler() http.Handler {
	read := http.NewServeMux()
	read.HandleFunc("GET /v1/me", s.me)
	read.HandleFunc("GET /v1/memories", s.list)
	read.HandleFunc("GET /v1/memories/{id}", s.get)

	signedIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.Auth.VerifySession(r.Context(), cookieValue(r, userCookie))
		if errors.Is(err, apperr.ErrUnauthorized) {
			err = errNotSignedIn
		}
		if err != nil {
			s.writeError(w, err)
			return
		}
		read.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, p)))
	})

	mux := http.NewServeMux()
	mux.Handle("/app/api/", http.StripPrefix("/app/api", signedIn))

	mux.HandleFunc("POST /app/login", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Key string `json:"key"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := decode(r, &in); err != nil {
			s.writeError(w, err)
			return
		}
		p, err := s.Auth.Verify(r.Context(), in.Key)
		if err != nil {
			time.Sleep(loginDelay)
			s.writeError(w, err)
			return
		}
		if p.UserID == "" {
			s.writeError(w, apperr.New(apperr.Forbidden, "sign in with a user key; org keys have no personal memory",
				apperr.Details{"reason": "org_key"}))
			return
		}
		token, err := s.Auth.OpenSession(r.Context(), p.KeyID)
		if err != nil {
			s.writeError(w, err)
			return
		}
		setSessionCookie(w, r, userCookie, "/app", token)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /app/logout", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Auth.CloseSession(r.Context(), cookieValue(r, userCookie)); err != nil {
			s.writeError(w, err)
			return
		}
		clearSessionCookie(w, userCookie, "/app")
		w.WriteHeader(http.StatusNoContent)
	})

	// The page's own files, plus the admin UI's stylesheet, icon and helpers;
	// nothing else of /admin is served here.
	own, _ := fs.Sub(appFiles, "app") // embedded above, so Sub cannot fail
	shared, _ := fs.Sub(uiFiles, "ui")
	files := map[string]fs.FS{"me.js": own, "lib.js": shared, "app.css": shared, "leaf.svg": shared}
	mux.HandleFunc("GET /app/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, own, "index.html")
	})
	mux.HandleFunc("GET /app/{file}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		fsys, ok := files[name]
		if !ok {
			s.writeError(w, apperr.New(apperr.NotFound, "not found", nil))
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, fsys, name)
	})
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/app/", http.StatusMovedPermanently)
	})
	return hardened(mux)
}
