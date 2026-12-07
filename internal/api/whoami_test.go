package api_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestWhoAmI: whoami answers who the caller is, what it belongs to, which
// workspace is in context, and which layers a remember there would accept.
func TestWhoAmI(t *testing.T) {
	e, pool := setup(t)
	w := build(t, e)
	caller := func(key string) any {
		p, err := e.au.Verify(context.Background(), key)
		must(t, err)
		return p
	}
	acmeWeb := map[string]any{"code": "forbidden", "message": "not a member of workspace acme/web",
		"details": map[string]any{"reason": "not_member", "workspace": "acme/web"}}
	for _, c := range []struct {
		name, key, header string
		args              map[string]any
		want              map[string]any
	}{
		{"user, org workspace from the header", w.ana, "acme/payments", nil, map[string]any{
			"caller": caller(w.ana), "orgs": map[string]any{"acme": "owner"},
			"workspaces": map[string]any{"acme/payments": "writer", "~/notes": "writer"}, "workspace": "acme/payments",
			"writable_layers": []any{"org", "user", "workspace", "user@workspace"}, "version": "test"}},
		{"reader", w.cat, "acme/payments", nil, map[string]any{
			"caller": caller(w.cat), "orgs": map[string]any{"acme": "member"},
			"workspaces": map[string]any{"acme/payments": "reader"}, "workspace": "acme/payments",
			"writable_layers": []any{"user", "user@workspace"}, "version": "test"}},
		{"no context: org admins may still write the org layer", w.ana, "", nil, map[string]any{
			"caller": caller(w.ana), "orgs": map[string]any{"acme": "owner"},
			"workspaces": map[string]any{"acme/payments": "writer", "~/notes": "writer"}, "workspace": nil,
			"writable_layers": []any{"org", "user"}, "version": "test"}},
		{"a personal workspace not created yet", w.ana, "", map[string]any{"workspace": "~/new"}, map[string]any{
			"caller": caller(w.ana), "orgs": map[string]any{"acme": "owner"},
			"workspaces": map[string]any{"acme/payments": "writer", "~/notes": "writer"}, "workspace": "~/new",
			"writable_layers": []any{"org", "user", "user@workspace"}, "version": "test"}},
		{"a workspace the caller is not in", w.cat, "acme/web", nil, map[string]any{
			"caller": caller(w.cat), "orgs": map[string]any{"acme": "member"},
			"workspaces": map[string]any{"acme/payments": "reader"}, "workspace": nil, "workspace_error": acmeWeb,
			"writable_layers": []any{}, "version": "test"}},
		{"org key", w.acme, "", nil, map[string]any{
			"caller": caller(w.acme), "orgs": map[string]any{}, "workspaces": map[string]any{}, "workspace": nil,
			"writable_layers": []any{"org"}, "version": "test"}},
		{"pinned key in its workspace", w.payKey, "acme/payments", nil, map[string]any{
			"caller": caller(w.payKey), "orgs": map[string]any{}, "workspaces": map[string]any{},
			"workspace": "acme/payments", "writable_layers": []any{"workspace"}, "version": "test"}},
	} {
		res, err := mcpSession(t, e, c.key, c.header).CallTool(context.Background(),
			&mcp.CallToolParams{Name: "whoami", Arguments: c.args})
		if err != nil || res.IsError {
			t.Errorf("%s: %v %+v", c.name, err, res)
			continue
		}
		got := roundTrip(t, res.StructuredContent)
		if want := roundTrip(t, c.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", c.name, got, want)
		}
		if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, `"writable_layers"`) {
			t.Errorf("%s: text content %s", c.name, text)
		}
	}

	// Asking about a personal workspace is a read: it creates nothing.
	var n int
	must(t, pool.QueryRow(context.Background(), `SELECT count(*) FROM workspaces WHERE slug = 'new'`).Scan(&n))
	if n != 0 {
		t.Errorf("whoami created %d workspaces", n)
	}
}

func roundTrip(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	must(t, err)
	var out any
	must(t, json.Unmarshal(b, &out))
	return out
}
