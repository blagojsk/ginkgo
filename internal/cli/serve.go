package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/version"
)

const shutdownGrace = 10 * time.Second

func serve(ctx context.Context, d deps, _ []string) error {
	adminToken := d.getenv("GINKGO_ADMIN_TOKEN")
	if adminToken != "" && len(adminToken) < api.MinAdminTokenLen {
		return fmt.Errorf("GINKGO_ADMIN_TOKEN must be at least %d characters (try: openssl rand -base64 36)",
			api.MinAdminTokenLen)
	}
	providers, publicURL, err := signInConfig(d.getenv)
	if err != nil {
		return err
	}
	if err := db.Check(ctx, d.pool); err != nil {
		return err
	}
	addr := d.getenv("GINKGO_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(d.stderr, nil))
	s := &api.Server{Store: d.st, Auth: d.au, Log: log, Version: version.Get().Version, AdminToken: adminToken,
		Providers: providers, PublicURL: publicURL}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second, // agents reuse connections
	}
	// Membership and key changes made by any process (the CLI included) are
	// announced; drop what they make stale, and everything after a reconnect.
	invalidations := db.NewListener(d.pool, log,
		func() { d.st.InvalidateAccess(); d.au.InvalidateAll() },
		func(payload string) { d.st.Invalidate(payload); d.au.Invalidate(payload) })
	listenCtx, stopListening := context.WithCancel(ctx)
	listening := make(chan struct{})
	go func() {
		invalidations.Run(listenCtx)
		close(listening)
	}()
	defer func() {
		stopListening()
		<-listening
	}()

	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		done <- srv.Shutdown(shutdown)
	}()
	log.Info("listening", "addr", ln.Addr().String(), "version", s.Version)
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		err = <-done // let in-flight requests finish
	}
	return err
}

// signInConfig reads the sign-in providers and the public URL from the
// environment (docs/design/sign-in.md §6). With no provider, sign-in is off.
func signInConfig(getenv func(string) string) ([]*auth.Provider, string, error) {
	var providers []*auth.Provider
	for _, p := range []struct {
		env string
		new func(id, secret string) *auth.Provider
	}{{"GOOGLE", auth.Google}, {"GITHUB", auth.GitHub}} {
		id, secret := getenv("GINKGO_"+p.env+"_CLIENT_ID"), getenv("GINKGO_"+p.env+"_CLIENT_SECRET")
		if (id == "") != (secret == "") {
			return nil, "", fmt.Errorf("set both GINKGO_%[1]s_CLIENT_ID and GINKGO_%[1]s_CLIENT_SECRET, or neither",
				p.env)
		}
		if id != "" {
			providers = append(providers, p.new(id, secret))
		}
	}
	public := strings.TrimRight(getenv("GINKGO_PUBLIC_URL"), "/")
	if len(providers) == 0 {
		return nil, public, nil
	}
	u, err := url.Parse(public)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || !auth.ValidRedirectURI(public) {
		return nil, "", errors.New("sign-in needs GINKGO_PUBLIC_URL, the https URL people reach ginkgo at " +
			"(e.g. https://memory.example.com)")
	}
	return providers, public, nil
}
