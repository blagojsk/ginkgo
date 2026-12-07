package api_test

import (
	"testing"

	"github.com/blagojsk/ginkgo/internal/store"
)

// TestKeyedWritesSayReplaced: remember and promote say whether they replaced
// a memory with the same key in the same scope, so a caller notices an upsert.
func TestKeyedWritesSayReplaced(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	ws := "acme/payments"
	post := func(path string, body any) map[string]any {
		t.Helper()
		var out map[string]any
		if c := e.do(w.ana, "POST", path, body, &out); c != 201 {
			t.Fatalf("POST %s: %d", path, c)
		}
		return out
	}
	mem := func(m store.NewMemory) map[string]any { return post("/v1/memories", m) }

	for _, c := range []struct {
		name string
		out  map[string]any
		want bool
	}{
		{"unkeyed", mem(store.NewMemory{Layer: "user", Content: "a"}), false},
		{"new key", mem(store.NewMemory{Layer: "user", Content: "b", Key: "editor.theme"}), false},
		{"same key, same scope", mem(store.NewMemory{Layer: "user", Content: "c", Key: "editor.theme"}), true},
		{"same key, other scope", mem(store.NewMemory{Layer: "user@workspace", Workspace: ws, Content: "d",
			Key: "editor.theme"}), false},
		{"promote over the same key", post("/v1/memories/"+w.anaPay.ID+"/promote",
			map[string]string{"layer": "user", "workspace": ws}), true},
		{"promote, unkeyed", post("/v1/memories/"+w.anaNotes.ID+"/promote", map[string]string{"layer": "user"}), false},
	} {
		if got, ok := c.out["replaced"].(bool); !ok || got != c.want {
			t.Errorf("%s: replaced %v, want %v", c.name, c.out["replaced"], c.want)
		}
	}

	// Only writes say it: reads leave it out.
	var got map[string]any
	e.do(w.ana, "GET", "/v1/memories/"+w.anaUser.ID, nil, &got)
	if _, ok := got["replaced"]; ok {
		t.Errorf("get: %v", got)
	}

	cs := mcpSession(t, e, w.ana, ws)
	out, isErr := call(t, cs, "remember", map[string]any{"content": "e", "layer": "user@workspace",
		"key": "editor.theme"})
	if isErr || out["replaced"] != true {
		t.Errorf("MCP remember: %v", out)
	}
	out, isErr = call(t, cs, "promote_memory", map[string]any{"id": w.anaNotes.ID, "layer": "user@workspace"})
	if isErr || out["replaced"] != false {
		t.Errorf("MCP promote: %v", out)
	}
}
