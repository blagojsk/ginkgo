// Package store owns the memories table. Every query filters on a scopeSet
// from access.go, so the HTTP, MCP and admin front ends cannot diverge.
// A memory the caller may not reach is reported as ErrNotFound, never as
// forbidden, so other people's memories don't leak their existence.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("memory not found")
	ErrInvalid  = errors.New("invalid input")
)

const (
	MaxContent   = 65536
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
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
	Score      *float64        `json:"score,omitempty"`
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

type Store struct {
	pool  *pgxpool.Pool
	cache accessCache
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool, cache: accessCache{m: map[string]*membership{}}}
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// selectFrom joins what's needed to describe a memory's scope.
const selectCols = `m.id::text, s.kind, coalesce(o.slug, wo.slug, ''), coalesce(w.slug, ''), w.owner_user_id IS NOT NULL,
	coalesce(u.handle, ''), m.key, m.content, m.tags, m.metadata, coalesce(au.handle, ak.name, ''),
	m.created_at, m.updated_at, ` + precedenceSQL

const fromJoins = ` FROM memories m
	JOIN scopes s ON s.id = m.scope_id
	LEFT JOIN orgs o ON o.id = s.org_id
	LEFT JOIN workspaces w ON w.id = s.workspace_id
	LEFT JOIN orgs wo ON wo.id = w.org_id
	LEFT JOIN users u ON u.id = s.user_id
	LEFT JOIN users au ON au.id = m.author_user_id
	LEFT JOIN api_keys ak ON ak.id = m.author_key_id AND m.author_user_id IS NULL`

func scanMemory(row pgx.Row, withScore bool) (*Memory, error) {
	var m Memory
	var kind, orgSlug, wsSlug, handle string
	var personal bool
	var meta []byte
	dest := []any{&m.ID, &kind, &orgSlug, &wsSlug, &personal, &handle, &m.Key, &m.Content, &m.Tags, &meta, &m.Author,
		&m.CreatedAt, &m.UpdatedAt, &m.Precedence}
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
	m.Layer = kindLayer[kind]
	m.Scope = scopePath(kind, orgSlug, wsSlug, personal, handle)
	m.Metadata = meta
	if m.Tags == nil {
		m.Tags = []string{}
	}
	return &m, nil
}

func scopePath(kind, org, ws string, personal bool, handle string) string {
	wsPath := org + "/" + ws
	if personal {
		wsPath = "~/" + ws
	}
	switch kind {
	case "org":
		return org
	case "user":
		return "@" + handle
	case "workspace":
		return wsPath
	default:
		return "@" + handle + " in " + wsPath
	}
}

// Create writes a memory into an explicitly chosen layer. If the memory has
// a key that already exists in that exact scope, it is updated instead.
func (s *Store) Create(ctx context.Context, p *Principal, in NewMemory) (*Memory, error) {
	if err := validContent(in.Content); err != nil {
		return nil, err
	}
	tags, err := normTags(in.Tags)
	if err != nil {
		return nil, err
	}
	if len(in.Metadata) == 0 {
		in.Metadata = json.RawMessage(`{}`)
	}
	if err := validMetadata(in.Metadata); err != nil {
		return nil, err
	}
	key, err := normKey(in.Key)
	if err != nil {
		return nil, err
	}
	w, err := s.resolveWorkspace(ctx, p, in.Workspace, true)
	if err != nil {
		return nil, err
	}
	t, err := s.writeTarget(ctx, p, in.Layer, w, in.Org)
	if err != nil {
		return nil, err
	}
	var author any
	if p.isUser() {
		author = p.UserID
	}
	var id string
	for attempt := 0; ; attempt++ {
		err = s.pool.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO scopes (kind, org_id, workspace_id, user_id) VALUES ($1, $2::uuid, $3::uuid, $4::uuid)
			ON CONFLICT DO NOTHING RETURNING id),
		sc AS (
			SELECT id FROM ins
			UNION ALL
			SELECT id FROM scopes WHERE kind = $1 AND org_id IS NOT DISTINCT FROM $2::uuid
			  AND workspace_id IS NOT DISTINCT FROM $3::uuid AND user_id IS NOT DISTINCT FROM $4::uuid
			LIMIT 1)
		INSERT INTO memories (scope_id, author_user_id, author_key_id, key, content, tags, metadata)
		SELECT id, $5::uuid, $6::uuid, $7, $8, $9, $10 FROM sc
		ON CONFLICT (scope_id, key) WHERE key IS NOT NULL DO UPDATE SET
			content = EXCLUDED.content, tags = EXCLUDED.tags, metadata = EXCLUDED.metadata,
			author_user_id = EXCLUDED.author_user_id, author_key_id = EXCLUDED.author_key_id, updated_at = now()
		RETURNING id::text`,
			t.kind, t.orgID, t.wsID, t.userID, author, p.KeyID, key, in.Content, tags, []byte(in.Metadata)).Scan(&id)
		// Two first writes racing to create a scope: the loser's snapshot
		// sees neither its insert nor the winner's row. Once more fixes it.
		if errors.Is(err, pgx.ErrNoRows) && attempt == 0 {
			continue
		}
		break
	}
	if err != nil {
		return nil, err
	}
	return s.byID(ctx, id)
}

func (s *Store) byID(ctx context.Context, id string) (*Memory, error) {
	return scanMemory(s.pool.QueryRow(ctx, `SELECT `+selectCols+fromJoins+` WHERE m.id = $1::uuid`, id), false)
}

// Get returns a memory the caller can reach from any context.
func (s *Store) Get(ctx context.Context, p *Principal, id string) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	ss, err := s.reachable(ctx, p, false)
	if err != nil {
		return nil, err
	}
	args := []any{id}
	return scanMemory(s.pool.QueryRow(ctx, `SELECT `+selectCols+fromJoins+` WHERE m.id = $1::uuid AND `+ss.where(&args), args...), false)
}

// Update changes a memory the caller may write; content, key, tags, metadata.
func (s *Store) Update(ctx context.Context, p *Principal, id string, patch Patch) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	ss, err := s.reachable(ctx, p, true)
	if err != nil {
		return nil, err
	}
	m, err := s.update(ctx, id, patch, &ss)
	return m, s.notWritable(ctx, p, id, err)
}

// notWritable turns "not found among writable" into 403 when the caller can
// at least read the memory, so agents get a useful error.
func (s *Store) notWritable(ctx context.Context, p *Principal, id string, err error) error {
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.Get(ctx, p, id); gerr == nil {
			return forbidden("you can read this memory but not change it")
		}
	}
	return err
}

func (s *Store) update(ctx context.Context, id string, patch Patch, ss *scopeSet) (*Memory, error) {
	args, err := patchArgs(patch)
	if err != nil {
		return nil, err
	}
	args = append([]any{id}, args...)
	where := ""
	if ss != nil {
		where = ` AND m.scope_id IN (SELECT s.id FROM scopes s WHERE ` + ss.where(&args) + `)`
	}
	var got string
	err = s.pool.QueryRow(ctx, `
		UPDATE memories m SET
			content    = COALESCE($2, m.content),
			key        = CASE WHEN $3::bool THEN NULLIF($4, '') ELSE m.key END,
			tags       = COALESCE($5::text[], m.tags),
			metadata   = COALESCE($6::jsonb, m.metadata),
			updated_at = now()
		WHERE m.id = $1::uuid`+where+` RETURNING m.id::text`, args...).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if isUniqueViolation(err) {
		return nil, invalid("another memory in this scope already has that key")
	}
	if err != nil {
		return nil, err
	}
	return s.byID(ctx, got)
}

func patchArgs(p Patch) ([]any, error) {
	if p.Content != nil {
		if err := validContent(*p.Content); err != nil {
			return nil, err
		}
	}
	key := ""
	if p.Key != nil {
		k, err := normKey(*p.Key)
		if err != nil {
			return nil, err
		}
		if k != nil {
			key = *k
		}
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
	return []any{p.Content, p.Key != nil, key, tags, meta}, nil
}

func (s *Store) Delete(ctx context.Context, p *Principal, id string) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	ss, err := s.reachable(ctx, p, true)
	if err != nil {
		return err
	}
	args := []any{id}
	tag, err := s.pool.Exec(ctx, `DELETE FROM memories m WHERE m.id = $1::uuid
		AND m.scope_id IN (SELECT s.id FROM scopes s WHERE `+ss.where(&args)+`)`, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.notWritable(ctx, p, id, ErrNotFound)
	}
	return nil
}

// Promote copies a memory the caller can read into another layer it may
// write (typically up: user@workspace → workspace). The original stays.
func (s *Store) Promote(ctx context.Context, p *Principal, id, layer, workspace, org string) (*Memory, error) {
	m, err := s.Get(ctx, p, id)
	if err != nil {
		return nil, err
	}
	in := NewMemory{Content: m.Content, Layer: layer, Workspace: workspace, Org: org, Tags: m.Tags, Metadata: m.Metadata}
	if m.Key != nil {
		in.Key = *m.Key
	}
	return s.Create(ctx, p, in)
}

// Search ranks by full-text relevance (any query term may match, English
// stemming) with a small boost per layer of precedence, falls back to
// trigram similarity on a full-text miss (typos), then applies key
// overrides. With no text it lists newest first.
func (s *Store) Search(ctx context.Context, p *Principal, q Query) ([]*Memory, error) {
	ss, err := s.querySet(ctx, p, q)
	if err != nil {
		return nil, err
	}
	var args []any
	scopeWhere := ss.where(&args)
	memWhere, err := memFilters(q, &args)
	if err != nil {
		return nil, err
	}
	lim := limit(q.Limit)
	var ms []*Memory
	// Each branch first picks the top ids using only memories + scopes, then
	// joins the descriptive columns for those rows alone.
	if terms := tsTerms(q.Text); terms == "" {
		if q.Before != "" {
			if !isUUID(q.Before) {
				return nil, invalid("before must be a memory id")
			}
			args = append(args, q.Before)
			memWhere += ` AND m.id < $` + itoa(len(args)) + `::uuid`
		}
		args = append(args, lim)
		l := `$` + itoa(len(args))
		// Newest first: walk each visible scope's (scope_id, id DESC) index.
		ms, err = s.query(ctx, `
			WITH hit AS (
				SELECT m.id FROM scopes s CROSS JOIN LATERAL (
					SELECT m.id FROM memories m WHERE m.scope_id = s.id AND `+memWhere+` ORDER BY m.id DESC LIMIT `+l+`) m
				WHERE `+scopeWhere+` ORDER BY m.id DESC LIMIT `+l+`)
			SELECT `+selectCols+` FROM hit JOIN `+strings.TrimPrefix(fromJoins, " FROM ")+` ON m.id = hit.id
			ORDER BY m.id DESC`, args, false)
	} else {
		ms, err = s.ranked(ctx, scopeWhere, memWhere, args,
			`m.tsv @@ to_tsquery('english', $T)`, `ts_rank_cd(m.tsv, to_tsquery('english', $T), 32)`, terms, lim)
		if err == nil && len(ms) == 0 {
			ms, err = s.ranked(ctx, scopeWhere, memWhere, args, `$T <% m.content`, `word_similarity($T, m.content)`, q.Text, lim)
		}
	}
	if err != nil || len(q.Layers) > 0 || q.All {
		// An explicit layer filter shows that layer as stored; all=true spans
		// unrelated workspaces, whose override chains must not mix.
		return ms, err
	}
	return s.applyOverrides(ctx, ss, ms, q.IncludeShadowed)
}

// querySet is the readable set for a query, narrowed by a layer filter.
func (s *Store) querySet(ctx context.Context, p *Principal, q Query) (scopeSet, error) {
	var ss scopeSet
	var err error
	if q.All {
		ss, err = s.reachable(ctx, p, false)
	} else {
		var w *wsContext
		if w, err = s.resolveWorkspace(ctx, p, q.Workspace, false); err == nil {
			ss, err = s.readable(ctx, p, w)
		}
	}
	if err != nil || len(q.Layers) == 0 {
		return ss, err
	}
	want := map[string]bool{}
	for _, l := range q.Layers {
		if _, ok := layerKind[l]; !ok {
			return ss, invalid("unknown layer " + strconv.Quote(l))
		}
		want[l] = true
	}
	if !want[LayerOrg] {
		ss.orgs = nil
	}
	if !want[LayerWorkspace] {
		ss.ws = nil
	}
	if !want[LayerUserWorkspace] {
		ss.uws = nil
	}
	ss.userGlobal = ss.userGlobal && want[LayerUser]
	return ss, nil
}

func (s *Store) query(ctx context.Context, sql string, args []any, withScore bool) ([]*Memory, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Memory{}
	for rows.Next() {
		m, err := scanMemory(rows, withScore)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// applyOverrides enforces precedence for keyed memories: among memories the
// caller can see with the same key, only the most specific layer's survives.
// A matching memory that is overridden is replaced by its override, even if
// the override itself didn't match the query.
func (s *Store) applyOverrides(ctx context.Context, ss scopeSet, ms []*Memory, includeShadowed bool) ([]*Memory, error) {
	var keys []string
	for _, m := range ms {
		if m.Key != nil {
			keys = append(keys, *m.Key)
		}
	}
	if len(keys) == 0 {
		return ms, nil
	}
	args := []any{keys}
	all, err := s.query(ctx, `SELECT `+selectCols+fromJoins+` WHERE m.key = ANY($1::text[]) AND `+ss.where(&args)+`
		ORDER BY m.key, `+precedenceSQL+` DESC`, args, false)
	if err != nil {
		return nil, err
	}
	byKey := map[string][]*Memory{}
	for _, m := range all {
		byKey[*m.Key] = append(byKey[*m.Key], m)
	}
	out := make([]*Memory, 0, len(ms))
	seen := map[string]bool{}
	push := func(m *Memory) {
		if !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	for _, m := range ms {
		if m.Key == nil {
			push(m)
			continue
		}
		// A memory is overridden only by a strictly higher layer; memories
		// at the same precedence (two orgs, say) don't shadow each other.
		chain := byKey[*m.Key] // sorted by precedence, highest first
		if len(chain) == 0 || chain[0].Precedence <= m.Precedence {
			c := *m
			for _, other := range chain {
				if other.Precedence < m.Precedence {
					c.Shadows++
				}
			}
			push(&c)
			continue
		}
		top := chain[0].Precedence
		for _, winner := range chain {
			if winner.Precedence != top {
				break
			}
			w := *winner
			w.Score = m.Score
			for _, other := range chain {
				if other.Precedence < top {
					w.Shadows++
				}
			}
			push(&w)
		}
		if includeShadowed {
			for _, lower := range chain {
				if lower.Precedence < top {
					l := *lower
					l.OverriddenBy = chain[0].ID
					push(&l)
				}
			}
		}
	}
	return out, nil
}

// ranked returns the best matches by relevance × a small precedence boost.
// $T in match/score is replaced by the search-term parameter.
func (s *Store) ranked(ctx context.Context, scopeWhere, memWhere string, args []any, match, score string, term any, lim int) ([]*Memory, error) {
	args = append(slices.Clone(args), term, lim)
	t, l := `$`+itoa(len(args)-1), `$`+itoa(len(args))
	match, score = strings.ReplaceAll(match, "$T", t), strings.ReplaceAll(score, "$T", t)
	return s.query(ctx, `
		WITH hit AS (
			SELECT m.id, (`+score+` * (1 + 0.1 * `+precedenceSQL+`))::float8 AS score
			FROM memories m JOIN scopes s ON s.id = m.scope_id
			WHERE `+scopeWhere+` AND `+memWhere+` AND `+match+`
			ORDER BY score DESC, m.id DESC LIMIT `+l+`)
		SELECT `+selectCols+`, hit.score FROM hit JOIN `+strings.TrimPrefix(fromJoins, " FROM ")+` ON m.id = hit.id
		ORDER BY hit.score DESC, m.id DESC`, args, true)
}

// memFilters are the non-access conditions on memories m.
func memFilters(q Query, args *[]any) (string, error) {
	where := "TRUE"
	if len(q.Tags) > 0 {
		tags, err := normTags(q.Tags)
		if err != nil {
			return "", err
		}
		*args = append(*args, tags)
		where += ` AND m.tags @> $` + itoa(len(*args)) + `::text[]`
	}
	if q.Key != "" {
		*args = append(*args, strings.ToLower(strings.TrimSpace(q.Key)))
		where += ` AND m.key = $` + itoa(len(*args))
	}
	return where, nil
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

func validContent(c string) error {
	if strings.TrimSpace(c) == "" {
		return invalid("content is required")
	}
	if len(c) > MaxContent {
		return invalid("content exceeds 64 KiB")
	}
	return nil
}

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

// normKey returns nil for no key.
func normKey(k string) (*string, error) {
	k = strings.ToLower(strings.TrimSpace(k))
	if k == "" {
		return nil, nil
	}
	if len(k) > MaxKeyLen {
		return nil, invalid("key exceeds 128 bytes")
	}
	return &k, nil
}

func normTags(in []string) ([]string, error) {
	if len(in) > MaxTags {
		return nil, invalid("at most 32 tags")
	}
	out := make([]string, 0, len(in))
	for _, t := range in {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || slices.Contains(out, t) {
			continue
		}
		if len(t) > MaxTagLen {
			return nil, invalid("tag exceeds 64 bytes")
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

type invalidError string

func (e invalidError) Error() string { return string(e) }
func (e invalidError) Unwrap() error { return ErrInvalid }

func invalid(msg string) error { return invalidError(msg) }

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func isUUID(s string) bool { return uuidRe.MatchString(s) }

func itoa(i int) string { return strconv.Itoa(i) }

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func isUniqueViolation(err error) bool { return pgCode(err) == "23505" }
func isCheckViolation(err error) bool  { return pgCode(err) == "23514" }
