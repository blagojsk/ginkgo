package cli_test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/blagojsk/ginkgo/internal/testidp"
)

func TestSignInConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db := dbEnv(t)
	const issuer = "https://id.example.com/realms/acme"
	public := func(url string) map[string]string {
		return oidcEnv(issuer, map[string]string{"GINKGO_PUBLIC_URL": url})
	}
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"no secret": {map[string]string{"GINKGO_OIDC_ISSUER": issuer, "GINKGO_OIDC_CLIENT_ID": "id"},
			"GINKGO_OIDC_CLIENT_SECRET"},
		"secret only": {map[string]string{"GINKGO_OIDC_CLIENT_SECRET": "s"}, "GINKGO_OIDC_ISSUER"},
		"http issuer": {oidcEnv("http://id.example.com", nil), "GINKGO_OIDC_ISSUER: the issuer must be an https URL"},
		"trust":       {oidcEnv(issuer, map[string]string{"GINKGO_OIDC_TRUST_EMAIL": "yes"}), "GINKGO_OIDC_TRUST_EMAIL"},
		"no url":      {oidcEnv(issuer, nil), "GINKGO_PUBLIC_URL"},
		"plain http":  {public("http://memory.example.com"), "GINKGO_PUBLIC_URL"},
		"with a path": {public("https://example.com/ginkgo"), "GINKGO_PUBLIC_URL"},
		"bad url":     {public("https://%zz"), "GINKGO_PUBLIC_URL"},
	} {
		env := maps.Clone(db)
		maps.Copy(env, c.env)
		if r := run(ctx, env, "serve"); r.code != 1 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s: %+v", name, r)
		}
	}

	// Configured, the server speaks OAuth at the public URL and names the provider.
	if r := run(context.Background(), db, "migrate"); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
	maps.Copy(db, public("https://memory.example.com/"))
	db["GINKGO_OIDC_NAME"] = "Acme SSO"
	base, _ := serve(t, db)
	for path, want := range map[string]string{
		"/.well-known/oauth-authorization-server": `"issuer":"https://memory.example.com"`,
		"/auth/providers":                         `"title":"Acme SSO"`,
	} {
		res, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if !strings.Contains(string(body), want) {
			t.Errorf("%s: %s", path, body)
		}
	}
}

func oidcEnv(issuer string, extra map[string]string) map[string]string {
	env := map[string]string{"GINKGO_OIDC_ISSUER": issuer, "GINKGO_OIDC_CLIENT_ID": testidp.ClientID,
		"GINKGO_OIDC_CLIENT_SECRET": testidp.ClientSecret}
	maps.Copy(env, extra)
	return env
}

// TestServeWithTheProviderDown: discovery is read when someone signs in, so
// a provider that is down at start stops neither the server nor keys, and
// sign-in works once it is back.
func TestServeWithTheProviderDown(t *testing.T) {
	idp := testidp.New(t)
	idp.Down = true
	env, ctx := dbEnv(t), context.Background()
	for _, args := range [][]string{{"migrate"}, {"user", "create", "ana"}} {
		if r := run(ctx, env, args...); r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	key := run(ctx, env, "key", "create", "@ana", "laptop")
	secret := regexp.MustCompile(`gk_[\w-]+`).FindString(key.stdout)
	if key.code != 0 || secret == "" {
		t.Fatalf("key create: %+v", key)
	}
	public := map[string]string{"GINKGO_PUBLIC_URL": "https://memory.example.com"}
	maps.Copy(env, oidcEnv(idp.Issuer, public))
	env["GINKGO_OIDC_TRUST_EMAIL"] = "true"
	base, _ := serve(t, env)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body), res.Header.Get("Location")
	}
	if len(idp.Hits) != 0 {
		t.Errorf("the provider was asked at start: %v", idp.Hits)
	}
	if c, body, _ := get("/v1/me"); c != 200 || !strings.Contains(body, `"ana"`) {
		t.Errorf("a key with the provider down: %d %s", c, body)
	}
	if c, body, _ := get("/auth/providers"); c != 200 || !strings.Contains(body, `"title":"single sign-on"`) {
		t.Errorf("providers: %d %s", c, body)
	}
	if c, _, _ := get("/auth/oidc/start?to=app"); c != http.StatusBadGateway {
		t.Errorf("sign-in with the provider down: %d", c)
	}
	idp.Down = false
	if c, _, to := get("/auth/oidc/start?to=app"); c != http.StatusFound || !strings.HasPrefix(to, idp.Issuer+"/authorize?") {
		t.Errorf("sign-in with the provider back: %d %s", c, to)
	}
}

func TestUserSignInCommands(t *testing.T) {
	env, ctx := dbEnv(t), context.Background()
	for _, args := range [][]string{
		{"migrate"},
		{"user", "create", "ana"},
		{"user", "link", "@ana", "oidc", "ana@acme.com"},
		{"user", "operator", "ana", "on"},
		{"user", "operator", "ana", "off"},
		{"user", "unlink", "ana", "oidc"},
	} {
		if r := run(ctx, env, args...); r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	for _, args := range [][]string{
		{"user", "link", "ana", "google", "ana@acme.com"},
		{"user", "unlink", "ana", "oidc"},
		{"user", "operator", "nobody", "on"},
	} {
		if r := run(ctx, env, args...); r.code != 1 || !strings.HasPrefix(r.stderr, "ginkgod: ") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := run(ctx, env, "user", "operator", "ana", "maybe"); r.code != 1 || !strings.Contains(r.stderr, "usage:") {
		t.Errorf("operator maybe: %+v", r)
	}
}
