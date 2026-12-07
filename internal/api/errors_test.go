package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/blagojsk/ginkgo/internal/api"
	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

type errorBody struct {
	Error *apperr.Error `json:"error"`
}

// raw sends a request and decodes an error body, whatever the status.
func (e *env) raw(key, method, path, body string, hdr map[string]string) (int, http.Header, errorBody) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.url+path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	var b errorBody
	json.NewDecoder(res.Body).Decode(&b) //nolint:errcheck // checked by the caller through b
	return res.StatusCode, res.Header, b
}

func TestErrorBodies(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	big := `{"layer":"user","content":"` + strings.Repeat("x", 200<<10) + `"}`
	for _, c := range []struct {
		name, key, method, path, body string
		status                        int
		code                          apperr.Code
		details                       apperr.Details
	}{
		{"unknown memory", w.ana, "GET", "/v1/memories/0190d0f0-0000-7000-8000-000000000000", "", 404,
			apperr.NotFound, apperr.Details{"resource": "memory"}},
		{"no layer", w.ana, "POST", "/v1/memories", `{"content":"x"}`, 400,
			apperr.Invalid, apperr.Details{"field": "layer", "reason": "required"}},
		{"unknown layer", w.ana, "POST", "/v1/memories", `{"content":"x","layer":"team"}`, 400,
			apperr.Invalid, apperr.Details{"field": "layer", "reason": "unknown", "value": "team"}},
		{"reader writes workspace", w.cat, "POST", "/v1/memories",
			`{"content":"x","layer":"workspace","workspace":"acme/payments"}`, 403,
			apperr.Forbidden, apperr.Details{"reason": "read_only", "workspace": "acme/payments"}},
		{"bad JSON", w.ana, "POST", "/v1/search", `{"query":`, 400,
			apperr.Invalid, apperr.Details{"reason": "malformed_json"}},
		{"too large", w.ana, "POST", "/v1/memories", big, 413, apperr.TooLarge, nil},
		{"bad key", "gk_nope", "GET", "/v1/me", "", 401, apperr.Unauthorized, nil},
	} {
		status, _, b := e.raw(c.key, c.method, c.path, c.body, nil)
		if status != c.status || b.Error == nil || b.Error.Code != c.code || b.Error.Message == "" {
			t.Errorf("%s: %d %+v", c.name, status, b.Error)
			continue
		}
		got, _ := json.Marshal(b.Error.Details)
		want, _ := json.Marshal(c.details)
		if !bytes.Equal(got, want) {
			t.Errorf("%s: details %s, want %s", c.name, got, want)
		}
	}
	status, hdr, b := e.raw("", "GET", "/v1/me", "", nil)
	if status != 401 || b.Error.Code != apperr.Unauthorized || hdr.Get("WWW-Authenticate") == "" {
		t.Errorf("missing bearer: %d %+v %v", status, b.Error, hdr)
	}

	// MCP tool errors carry the same body as their text.
	cs := mcpSession(t, e, w.eve, "")
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_memory",
		Arguments: map[string]any{"id": w.org.ID}})
	if err != nil || !res.IsError {
		t.Fatalf("eve get_memory: %v %+v", err, res)
	}
	if json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &b) != nil || b.Error.Code != apperr.NotFound {
		t.Errorf("MCP error body: %+v", res.Content[0])
	}

	// The admin API and UI use it too.
	a := newAdmin(t, e)
	a.req("POST", "/admin/login", map[string]string{"token": adminToken}, nil)
	for _, c := range []struct {
		method, path string
		body         any
		status       int
		code         apperr.Code
	}{
		{"POST", "/admin/api/users", map[string]string{"handle": "ana"}, 409, apperr.Conflict},
		{"POST", "/admin/app.js", nil, 405, apperr.MethodNotAllowed},
		{"GET", "/admin/api/orgs/nope", nil, 404, apperr.NotFound},
	} {
		res, body := a.req(c.method, c.path, c.body, nil)
		if json.Unmarshal(body, &b) != nil || res.StatusCode != c.status || b.Error.Code != c.code {
			t.Errorf("admin %s %s: %d %s", c.method, c.path, res.StatusCode, body)
		}
	}
}

// TestMCPErrorDetails: a refused tool call carries the same code and details
// as the HTTP API gives for the same refusal.
func TestMCPErrorDetails(t *testing.T) {
	e, _ := setup(t)
	w := build(t, e)
	readOnly := apperr.Details{"reason": "read_only", "workspace": "acme/payments"}
	for _, c := range []struct {
		name, key, tool string
		args            map[string]any
		code            apperr.Code
		details         apperr.Details
	}{
		{"unknown memory", w.ana, "get_memory", map[string]any{"id": "0190d0f0-0000-7000-8000-000000000000"},
			apperr.NotFound, apperr.Details{"resource": "memory"}},
		{"no layer", w.ana, "remember", map[string]any{"content": "x", "layer": ""},
			apperr.Invalid, apperr.Details{"field": "layer", "reason": "required"}},
		{"unknown layer", w.ana, "remember", map[string]any{"content": "x", "layer": "team"},
			apperr.Invalid, apperr.Details{"field": "layer", "reason": "unknown", "value": "team"}},
		{"reader writes workspace", w.cat, "remember",
			map[string]any{"content": "x", "layer": "workspace", "workspace": "acme/payments"},
			apperr.Forbidden, readOnly},
		{"reader edits", w.cat, "update_memory", map[string]any{"id": w.payWS.ID, "content": "x"},
			apperr.Forbidden, apperr.Details{"reason": "read_only"}},
		{"not a member", w.cat, "recall", map[string]any{"workspace": "acme/web"},
			apperr.Forbidden, apperr.Details{"reason": "not_member", "workspace": "acme/web"}},
		{"promote into its own scope", w.ana, "promote_memory",
			map[string]any{"id": w.payWS.ID, "layer": "workspace", "workspace": "acme/payments"},
			apperr.Invalid, apperr.Details{"field": "layer", "reason": "same_scope"}},
	} {
		res, err := mcpSession(t, e, c.key, "").CallTool(context.Background(),
			&mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil || !res.IsError {
			t.Errorf("%s: %v %+v", c.name, err, res)
			continue
		}
		var b errorBody
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &b); err != nil || b.Error == nil ||
			b.Error.Code != c.code {
			t.Errorf("%s: %v %+v", c.name, err, res.Content[0])
			continue
		}
		if got, want := mustJSON(t, b.Error.Details), mustJSON(t, c.details); !bytes.Equal(got, want) {
			t.Errorf("%s: details %s, want %s", c.name, got, want)
		}
	}
}

// TestInternalErrorsAreHidden: a failing database surfaces as a bare
// "internal" error over HTTP and MCP, and the cause goes to the log only.
func TestInternalErrorsAreHidden(t *testing.T) {
	e, pool := setup(t)
	w := build(t, e)
	broken := testdb.Open(t)
	broken.Close()
	var logged bytes.Buffer
	srv := httptest.NewServer((&api.Server{Store: store.New(broken), Auth: auth.New(pool),
		Log: slog.New(slog.NewTextHandler(&logged, nil)), AdminToken: adminToken}).Handler())
	t.Cleanup(srv.Close)
	e2 := &env{t: t, url: srv.URL, st: e.st, au: e.au}

	status, _, b := e2.raw(w.ana, "GET", "/v1/memories/"+w.org.ID, "", nil)
	if status != 500 || b.Error.Code != apperr.Internal || b.Error.Message != "internal error" ||
		b.Error.Details != nil {
		t.Errorf("HTTP: %d %+v", status, b.Error)
	}
	cs := mcpSession(t, e2, w.ana, "")
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "recall", Arguments: map[string]any{}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"code":"internal"`) {
		t.Errorf("MCP: %v %+v", err, res)
	}
	if strings.Count(logged.String(), "closed pool") < 2 {
		t.Errorf("log: %s", logged.String())
	}
	req, _ := http.NewRequest("GET", srv.URL+"/v1/memories/"+w.org.ID, nil)
	req.Header.Set("Authorization", "Bearer "+w.ana)
	res2, err := http.DefaultClient.Do(req)
	testdb.Must(t, err)
	body, err := io.ReadAll(res2.Body)
	res2.Body.Close()
	testdb.Must(t, err)
	for _, text := range []string{string(body), res.Content[0].(*mcp.TextContent).Text} {
		if text = strings.TrimSpace(text); text != `{"error":{"code":"internal","message":"internal error"}}` {
			t.Errorf("the client got %s", text)
		}
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	testdb.Must(t, err)
	return b
}
