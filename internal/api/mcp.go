package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
)

const instructions = `ginkgo is your long-term memory. Memories are either private (only you can read them) or public (every agent in your space can read them; only the author can change them).
Call recall before starting work that may relate to something seen before. Call remember for durable facts, decisions, preferences and lessons worth keeping; keep each memory to one self-contained fact and add a few tags. Use public only for knowledge useful to other agents.`

func (s *Server) mcpHandler() http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "ginkgo", Title: "ginkgo memory", Version: s.Version},
		&mcp.ServerOptions{Instructions: instructions})
	s.addTools(srv)

	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// Behind nginx every request arrives from 127.0.0.1 with the public
		// Host header; the rebinding guard would reject them all. Bearer
		// auth below is what protects this endpoint.
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        maxBody,
	})

	verify := func(ctx context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		a, err := s.Auth.Verify(ctx, token)
		if errors.Is(err, auth.ErrUnauthorized) {
			return nil, mcpauth.ErrInvalidToken
		}
		if err != nil {
			s.Log.Error("verify token", "err", err)
			return nil, err
		}
		return &mcpauth.TokenInfo{UserID: a.ID, Extra: map[string]any{"agent": a}}, nil
	}
	return mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(h)
}

func caller(req *mcp.CallToolRequest) *store.Agent {
	if req.Extra == nil || req.Extra.TokenInfo == nil {
		return nil
	}
	a, _ := req.Extra.TokenInfo.Extra["agent"].(*store.Agent)
	return a
}

type rememberIn struct {
	Content    string         `json:"content" jsonschema:"the memory text: one self-contained fact, decision, preference or lesson"`
	Visibility string         `json:"visibility,omitempty" jsonschema:"private (default, only you can read it) or public (every agent in your space can read it)"`
	Tags       []string       `json:"tags,omitempty" jsonschema:"short lowercase labels for filtering, e.g. project names or topics"`
	Metadata   map[string]any `json:"metadata,omitempty" jsonschema:"optional structured data kept with the memory"`
}

type recallIn struct {
	Query      string   `json:"query,omitempty" jsonschema:"natural-language search; omit to list the newest memories"`
	Tags       []string `json:"tags,omitempty" jsonschema:"only memories that carry all of these tags"`
	Visibility string   `json:"visibility,omitempty" jsonschema:"private or public; omit to search both"`
	Mine       bool     `json:"mine,omitempty" jsonschema:"only memories you wrote"`
	Limit      int      `json:"limit,omitempty" jsonschema:"max results, default 20, max 100"`
}

type idIn struct {
	ID string `json:"id" jsonschema:"memory id"`
}

type updateIn struct {
	ID         string         `json:"id" jsonschema:"memory id (you must be its author)"`
	Content    *string        `json:"content,omitempty" jsonschema:"new text"`
	Visibility *string        `json:"visibility,omitempty" jsonschema:"private or public"`
	Tags       *[]string      `json:"tags,omitempty" jsonschema:"replaces all tags"`
	Metadata   map[string]any `json:"metadata,omitempty" jsonschema:"replaces metadata"`
}

func rawJSON(m map[string]any) (json.RawMessage, error) {
	if m == nil {
		return nil, nil
	}
	return json.Marshal(m)
}

func (s *Server) addTools(srv *mcp.Server) {
	destructive := true

	mcp.AddTool(srv, &mcp.Tool{Name: "remember", Description: "Store a new memory."},
		func(ctx context.Context, req *mcp.CallToolRequest, in rememberIn) (*mcp.CallToolResult, any, error) {
			meta, err := rawJSON(in.Metadata)
			if err != nil {
				return nil, nil, err
			}
			m, err := s.Store.Create(ctx, caller(req), store.NewMemory{
				Content: in.Content, Visibility: in.Visibility, Tags: in.Tags, Metadata: meta})
			return nil, m, s.toolErr(err)
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "recall", Description: "Search your private memories and your space's public memories, best matches first.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in recallIn) (*mcp.CallToolResult, any, error) {
			ms, err := s.Store.Search(ctx, caller(req), store.Query{
				Text: in.Query, Tags: in.Tags, Visibility: in.Visibility, Mine: in.Mine, Limit: in.Limit})
			return nil, map[string]any{"memories": ms}, s.toolErr(err)
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "get_memory", Description: "Fetch one memory by id.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, any, error) {
			m, err := s.Store.Get(ctx, caller(req), in.ID)
			return nil, m, s.toolErr(err)
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "update_memory", Description: "Change a memory you wrote. Omitted fields stay as they are.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in updateIn) (*mcp.CallToolResult, any, error) {
			p := store.Patch{Content: in.Content, Visibility: in.Visibility, Tags: in.Tags}
			if in.Metadata != nil {
				meta, err := rawJSON(in.Metadata)
				if err != nil {
					return nil, nil, err
				}
				p.Metadata = &meta
			}
			m, err := s.Store.Update(ctx, caller(req), in.ID, p)
			return nil, m, s.toolErr(err)
		})

	mcp.AddTool(srv, &mcp.Tool{Name: "forget", Description: "Delete a memory you wrote.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive, IdempotentHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, any, error) {
			err := s.Store.Delete(ctx, caller(req), in.ID)
			return nil, map[string]any{"deleted": err == nil, "id": in.ID}, s.toolErr(err)
		})
}

// toolErr passes caller mistakes through as tool errors and hides internals.
func (s *Server) toolErr(err error) error {
	if err == nil || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalid) {
		return err
	}
	s.Log.Error("tool failed", "err", err)
	return errors.New("internal error")
}
