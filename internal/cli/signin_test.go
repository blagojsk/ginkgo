package cli_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSignInConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db := dbEnv(t)
	google := map[string]string{"GINKGO_GOOGLE_CLIENT_ID": "id", "GINKGO_GOOGLE_CLIENT_SECRET": "secret"}
	with := func(extra map[string]string) map[string]string {
		env := maps.Clone(google)
		maps.Copy(env, extra)
		return env
	}
	for name, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"id only":     {map[string]string{"GINKGO_GITHUB_CLIENT_ID": "id"}, "GINKGO_GITHUB_CLIENT_SECRET"},
		"no url":      {google, "GINKGO_PUBLIC_URL"},
		"plain http":  {with(map[string]string{"GINKGO_PUBLIC_URL": "http://memory.example.com"}), "GINKGO_PUBLIC_URL"},
		"with a path": {with(map[string]string{"GINKGO_PUBLIC_URL": "https://example.com/ginkgo"}), "GINKGO_PUBLIC_URL"},
		"bad url":     {with(map[string]string{"GINKGO_PUBLIC_URL": "https://%zz"}), "GINKGO_PUBLIC_URL"},
	} {
		env := maps.Clone(db)
		maps.Copy(env, c.env)
		if r := run(ctx, env, "serve"); r.code != 1 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s: %+v", name, r)
		}
	}

	// Configured, the server offers both providers at the public URL.
	env := db
	if r := run(context.Background(), env, "migrate"); r.code != 0 {
		t.Fatalf("migrate: %+v", r)
	}
	maps.Copy(env, map[string]string{"GINKGO_GOOGLE_CLIENT_ID": "g", "GINKGO_GOOGLE_CLIENT_SECRET": "gs",
		"GINKGO_GITHUB_CLIENT_ID": "h", "GINKGO_GITHUB_CLIENT_SECRET": "hs",
		"GINKGO_PUBLIC_URL": "https://memory.example.com/"})
	base, _ := serve(t, env)
	res, err := http.Get(base + "/.well-known/oauth-authorization-server")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	json.NewDecoder(res.Body).Decode(&meta) //nolint:errcheck
	res.Body.Close()
	if meta["issuer"] != "https://memory.example.com" {
		t.Errorf("issuer: %v", meta["issuer"])
	}
}

func TestUserSignInCommands(t *testing.T) {
	env, ctx := dbEnv(t), context.Background()
	for _, args := range [][]string{
		{"migrate"},
		{"user", "create", "ana"},
		{"user", "link", "@ana", "google", "ana@acme.com"},
		{"user", "operator", "ana", "on"},
		{"user", "operator", "ana", "off"},
		{"user", "unlink", "ana", "google"},
	} {
		if r := run(ctx, env, args...); r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	for _, args := range [][]string{
		{"user", "link", "ana", "okta", "x"},
		{"user", "unlink", "ana", "google"},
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
