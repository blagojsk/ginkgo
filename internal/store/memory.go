package store

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

const (
	MaxContent   = 65536
	MaxMetadata  = 16384
	MaxTags      = 32
	MaxTagLen    = 64
	MaxKeyLen    = 128
	MaxLimit     = 100
	DefaultLimit = 20
)

type Memory struct {
	ID         string          `json:"id"`
	Layer      string          `json:"layer"`
	Scope      string          `json:"scope"`
	Precedence int             `json:"precedence"`
	Key        *string         `json:"key,omitempty"`
	Content    string          `json:"content"`
	Tags       []string        `json:"tags"`
	Metadata   json.RawMessage `json:"metadata"`
	Author     string          `json:"author,omitempty"`
	// PromotedFrom is the id of the memory this one was promoted from, while
	// that one exists. It says nothing of who wrote that one.
	PromotedFrom *string   `json:"promoted_from,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Score        *float64  `json:"score,omitempty"`
	// Replaced is set only on what a write returns: whether it replaced a
	// memory with the same key in the same scope.
	Replaced *bool `json:"replaced,omitempty"`
	// Shadows counts lower-precedence memories with the same key that this
	// one overrides. OverriddenBy is set (only with include_shadowed) on a
	// memory that a higher-precedence one overrides.
	Shadows      int    `json:"shadows,omitempty"`
	OverriddenBy string `json:"overridden_by,omitempty"`
}

type NewMemory struct {
	Content   string          `json:"content"`
	Layer     string          `json:"layer"`
	Workspace string          `json:"workspace,omitempty"`
	Org       string          `json:"org,omitempty"`
	Key       string          `json:"key,omitempty"`
	Tags      []string        `json:"tags,omitempty"`
	Metadata  json.RawMessage `json:"metadata,omitempty"`
}

// Patch fields left nil are unchanged. Key "" removes the key.
type Patch struct {
	Content  *string          `json:"content,omitempty"`
	Key      *string          `json:"key,omitempty"`
	Tags     *[]string        `json:"tags,omitempty"`
	Metadata *json.RawMessage `json:"metadata,omitempty"`
}

// Query is a recall. With a workspace it searches the union of the layers
// visible from that workspace; without one, org + personal global layers.
// All searches everything the caller can reach, ignoring context.
type Query struct {
	Text            string   `json:"query,omitempty"`
	Workspace       string   `json:"workspace,omitempty"`
	Layers          []string `json:"layers,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Key             string   `json:"key,omitempty"`
	IncludeShadowed bool     `json:"include_shadowed,omitempty"`
	All             bool     `json:"all,omitempty"`
	Limit           int      `json:"limit,omitempty"`
	Before          string   `json:"before,omitempty"`
}

func field(name, reason string) apperr.Details {
	return apperr.Details{"field": name, "reason": reason}
}

func tooLong(name string, max int) apperr.Details {
	return apperr.Details{"field": name, "reason": "too_long", "max_bytes": max}
}

func validContent(c string) error {
	if strings.TrimSpace(c) == "" {
		return invalid("content is required", field("content", "required"))
	}
	if len(c) > MaxContent {
		return invalid("content exceeds 64 KiB", tooLong("content", MaxContent))
	}
	return nil
}

func validMetadata(m json.RawMessage) error {
	var obj map[string]any
	if err := json.Unmarshal(m, &obj); err != nil || obj == nil {
		return invalid("metadata must be a JSON object", field("metadata", "malformed"))
	}
	if len(m) > MaxMetadata {
		return invalid("metadata exceeds 16 KiB", tooLong("metadata", MaxMetadata))
	}
	return nil
}

// normKey returns nil for no key.
func normKey(k string) (*string, error) {
	k = strings.ToLower(strings.TrimSpace(k))
	if k == "" {
		return nil, nil
	}
	if len(k) > MaxKeyLen {
		return nil, invalid("key exceeds 128 bytes", tooLong("key", MaxKeyLen))
	}
	return &k, nil
}

func normTags(in []string) ([]string, error) {
	if len(in) > MaxTags {
		return nil, invalid("at most 32 tags", apperr.Details{"field": "tags", "reason": "too_many", "max": MaxTags})
	}
	out := make([]string, 0, len(in))
	for _, t := range in {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || slices.Contains(out, t) {
			continue
		}
		if len(t) > MaxTagLen {
			return nil, invalid("tag exceeds 64 bytes", tooLong("tags", MaxTagLen))
		}
		out = append(out, t)
	}
	return out, nil
}

func limit(n int) int {
	if n <= 0 {
		return DefaultLimit
	}
	return min(n, MaxLimit)
}
