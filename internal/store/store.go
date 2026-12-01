// Package store is the only code that touches the memories table. Every query
// carries the access rule, so the HTTP and MCP front ends cannot diverge:
//
//   - read:          same space AND (visibility = 'public' OR owner = caller)
//   - update/delete: owner = caller
//
// A memory the caller may not see is reported as ErrNotFound, never as
// forbidden, so private memories don't leak their existence.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("memory not found")
	ErrInvalid  = errors.New("invalid input")
)

const (
	Private = "private"
	Public  = "public"

	MaxContent   = 65536
	MaxTags      = 32
	MaxTagLen    = 64
	MaxLimit     = 100
	DefaultLimit = 20
)

// Agent is the authenticated caller.
type Agent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	SpaceID string `json:"space_id"`
}

type Memory struct {
	ID         string          `json:"id"`
	OwnerID    string          `json:"owner_id"`
	Visibility string          `json:"visibility"`
	Content    string          `json:"content"`
	Tags       []string        `json:"tags"`
	Metadata   json.RawMessage `json:"metadata"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Score      *float64        `json:"score,omitempty"`
}

type NewMemory struct {
	Content    string          `json:"content"`
	Visibility string          `json:"visibility,omitempty"`
	Tags       []string        `json:"tags,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

// Patch fields left nil are unchanged.
type Patch struct {
	Content    *string          `json:"content,omitempty"`
	Visibility *string          `json:"visibility,omitempty"`
	Tags       *[]string        `json:"tags,omitempty"`
	Metadata   *json.RawMessage `json:"metadata,omitempty"`
}

// Query filters List and Search. Visibility "" means both segments the caller
// can see; "private" means only the caller's own private memories; "public"
// means the space's public memories (from any agent).
type Query struct {
	Text       string   `json:"query,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Visibility string   `json:"visibility,omitempty"`
	Mine       bool     `json:"mine,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Before     string   `json:"before,omitempty"`
}

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const cols = `id::text, owner_id::text, visibility, content, tags, metadata, created_at, updated_at`

// readable is the access predicate; $1 = caller space, $2 = caller agent.
const readable = `space_id = $1::uuid AND (visibility = 'public' OR owner_id = $2::uuid)`

func scan(row pgx.Row, withScore bool) (*Memory, error) {
	var m Memory
	var meta []byte
	dest := []any{&m.ID, &m.OwnerID, &m.Visibility, &m.Content, &m.Tags, &meta, &m.CreatedAt, &m.UpdatedAt}
	if withScore {
		m.Score = new(float64)
		dest = append(dest, m.Score)
	}
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	m.Metadata = meta
	if m.Tags == nil {
		m.Tags = []string{}
	}
	return &m, nil
}

func (s *Store) Create(ctx context.Context, a *Agent, in NewMemory) (*Memory, error) {
	if in.Visibility == "" {
		in.Visibility = Private
	}
	if err := validate(&in.Content, &in.Visibility, &in.Tags, &in.Metadata); err != nil {
		return nil, err
	}
	return scan(s.pool.QueryRow(ctx, `
		INSERT INTO memories (space_id, owner_id, visibility, content, tags, metadata)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6)
		RETURNING `+cols,
		a.SpaceID, a.ID, in.Visibility, in.Content, in.Tags, []byte(in.Metadata)), false)
}

func (s *Store) Get(ctx context.Context, a *Agent, id string) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	return scan(s.pool.QueryRow(ctx, `SELECT `+cols+` FROM memories WHERE `+readable+` AND id = $3::uuid`,
		a.SpaceID, a.ID, id), false)
}

func (s *Store) Update(ctx context.Context, a *Agent, id string, p Patch) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	args, err := patchArgs(p)
	if err != nil {
		return nil, err
	}
	return scan(s.pool.QueryRow(ctx, updateSQL+` AND owner_id = $6::uuid RETURNING `+cols,
		append([]any{id}, append(args, a.ID)...)...), false)
}

// updateSQL takes $1 = id and $2..$5 from patchArgs; callers append the
// ownership condition (or none, for the admin).
const updateSQL = `
	UPDATE memories SET
		content    = COALESCE($2, content),
		visibility = COALESCE($3, visibility),
		tags       = COALESCE($4::text[], tags),
		metadata   = COALESCE($5::jsonb, metadata),
		updated_at = now()
	WHERE id = $1::uuid`

func patchArgs(p Patch) ([]any, error) {
	if p.Content != nil {
		if err := validContent(*p.Content); err != nil {
			return nil, err
		}
	}
	if p.Visibility != nil && !validVisibility(*p.Visibility) {
		return nil, invalid("visibility must be 'private' or 'public'")
	}
	var tags []string // nil leaves tags unchanged; empty slice clears them
	if p.Tags != nil {
		t, err := normTags(*p.Tags)
		if err != nil {
			return nil, err
		}
		tags = t
	}
	var meta []byte
	if p.Metadata != nil {
		if err := validMetadata(*p.Metadata); err != nil {
			return nil, err
		}
		meta = *p.Metadata
	}
	return []any{p.Content, p.Visibility, tags, meta}, nil
}

func (s *Store) Delete(ctx context.Context, a *Agent, id string) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM memories WHERE id = $1::uuid AND owner_id = $2::uuid`, id, a.ID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Search ranks memories by full-text relevance (any query term may match,
// English stemming). If nothing matches it falls back to trigram word
// similarity, which catches typos. With no query text it lists newest first.
func (s *Store) Search(ctx context.Context, a *Agent, q Query) ([]*Memory, error) {
	terms := tsTerms(q.Text)
	if terms == "" {
		return s.list(ctx, a, q)
	}
	where, args, err := filters(a, q)
	if err != nil {
		return nil, err
	}
	n := len(args)
	lim := limit(q.Limit)

	// Full-text first: GIN-indexed and sub-millisecond.
	ms, err := s.query(ctx, `
		WITH q AS (SELECT to_tsquery('english', $`+itoa(n+1)+`) AS tsq)
		SELECT `+cols+`, ts_rank_cd(tsv, q.tsq, 32)::float8 AS score
		FROM memories, q
		WHERE `+where+` AND tsv @@ q.tsq
		ORDER BY score DESC, id DESC
		LIMIT $`+itoa(n+2), append(args, terms, lim), true)
	if err != nil || len(ms) > 0 {
		return ms, err
	}

	// Nothing matched: likely a typo or partial word. Trigram similarity is
	// an order of magnitude slower, so it only runs on a full-text miss.
	return s.query(ctx, `
		SELECT `+cols+`, word_similarity($`+itoa(n+1)+`, content)::float8 AS score
		FROM memories
		WHERE `+where+` AND $`+itoa(n+1)+` <% content
		ORDER BY score DESC, id DESC
		LIMIT $`+itoa(n+2), append(args, q.Text, lim), true)
}

func (s *Store) List(ctx context.Context, a *Agent, q Query) ([]*Memory, error) {
	return s.list(ctx, a, q)
}

func (s *Store) list(ctx context.Context, a *Agent, q Query) ([]*Memory, error) {
	where, args, err := filters(a, q)
	if err != nil {
		return nil, err
	}
	if q.Before != "" {
		if !isUUID(q.Before) {
			return nil, invalid("before must be a memory id")
		}
		args = append(args, q.Before)
		where += ` AND id < $` + itoa(len(args)) + `::uuid`
	}
	args = append(args, limit(q.Limit))
	return s.query(ctx, `SELECT `+cols+` FROM memories WHERE `+where+` ORDER BY id DESC LIMIT $`+itoa(len(args)), args, false)
}

func (s *Store) query(ctx context.Context, sql string, args []any, withScore bool) ([]*Memory, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Memory{}
	for rows.Next() {
		m, err := scan(rows, withScore)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// filters always starts from the access predicate and only narrows it.
func filters(a *Agent, q Query) (string, []any, error) {
	where := readable
	args := []any{a.SpaceID, a.ID}
	switch q.Visibility {
	case "":
	case Private:
		where += ` AND visibility = 'private'`
	case Public:
		where += ` AND visibility = 'public'`
	default:
		return "", nil, invalid("visibility must be 'private' or 'public'")
	}
	if q.Mine {
		where += ` AND owner_id = $2::uuid`
	}
	if len(q.Tags) > 0 {
		tags, err := normTags(q.Tags)
		if err != nil {
			return "", nil, err
		}
		args = append(args, tags)
		where += ` AND tags @> $` + itoa(len(args)) + `::text[]`
	}
	return where, args, nil
}

// tsTerms turns free text into an OR-query of plain word tokens. Agents ask in
// natural language, so requiring every word (AND) would usually find nothing.
// Tokens are letters and digits only, so the result is always valid tsquery.
func tsTerms(text string) string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(w) > 64 || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
		if len(out) == 32 {
			break
		}
	}
	return strings.Join(out, " | ")
}

func validate(content, visibility *string, tags *[]string, meta *json.RawMessage) error {
	if err := validContent(*content); err != nil {
		return err
	}
	if !validVisibility(*visibility) {
		return invalid("visibility must be 'private' or 'public'")
	}
	t, err := normTags(*tags)
	if err != nil {
		return err
	}
	*tags = t
	if len(*meta) == 0 {
		*meta = json.RawMessage(`{}`)
	}
	return validMetadata(*meta)
}

func validContent(c string) error {
	if strings.TrimSpace(c) == "" {
		return invalid("content is required")
	}
	if len(c) > MaxContent {
		return invalid("content exceeds 64 KiB")
	}
	return nil
}

func validVisibility(v string) bool { return v == Private || v == Public }

func validMetadata(m json.RawMessage) error {
	var obj map[string]any
	if err := json.Unmarshal(m, &obj); err != nil || obj == nil {
		return invalid("metadata must be a JSON object")
	}
	if len(m) > 16384 {
		return invalid("metadata exceeds 16 KiB")
	}
	return nil
}

func normTags(in []string) ([]string, error) {
	if len(in) > MaxTags {
		return nil, invalid("at most 32 tags")
	}
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, t := range in {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			continue
		}
		if len(t) > MaxTagLen {
			return nil, invalid("tag exceeds 64 bytes")
		}
		seen[t] = true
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

type invalidError string

func (e invalidError) Error() string { return string(e) }
func (e invalidError) Unwrap() error { return ErrInvalid }

func invalid(msg string) error { return invalidError(msg) }

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUID(s string) bool { return uuidRe.MatchString(s) }

func itoa(i int) string { return strconv.Itoa(i) }
