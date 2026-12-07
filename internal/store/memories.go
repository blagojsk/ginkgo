package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// source is the memory a promote copies.
type source struct{ id, scopeID string }

func userOf(p *Principal) *string {
	if p.isUser() {
		return &p.UserID
	}
	return nil
}

// rowQuerier is a pool or a transaction.
type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// insertMemory finds or creates the scope ($1-$4), then inserts or, on its
// key, replaces the memory, and reads it back. A promote ($11, $12) inserts
// nothing into its source's own scope.
const insertMemory = `
	WITH existing AS (
		SELECT id, kind, org_id, workspace_id, user_id FROM scopes
		WHERE kind = $1 AND org_id IS NOT DISTINCT FROM $2::uuid
		  AND workspace_id IS NOT DISTINCT FROM $3::uuid AND user_id IS NOT DISTINCT FROM $4::uuid),
	added AS (
		-- DO UPDATE, unlike DO NOTHING, also returns a row a racing first write just committed.
		INSERT INTO scopes (kind, org_id, workspace_id, user_id)
		SELECT $1, $2::uuid, $3::uuid, $4::uuid WHERE NOT EXISTS (SELECT FROM existing)
		ON CONFLICT (kind, org_id, workspace_id, user_id) DO UPDATE SET kind = EXCLUDED.kind
		RETURNING id, kind, org_id, workspace_id, user_id),
	sc AS (SELECT * FROM existing UNION ALL SELECT * FROM added),
	mem AS (
		INSERT INTO memories (scope_id, author_user_id, author_key_id, promoted_from, key, content, tags, metadata)
		SELECT id, $5::uuid, $6::uuid, $11::uuid, $7, $8, $9, $10 FROM sc WHERE id IS DISTINCT FROM $12::uuid
		ON CONFLICT (scope_id, key) WHERE key IS NOT NULL DO UPDATE SET
			content = EXCLUDED.content, tags = EXCLUDED.tags, metadata = EXCLUDED.metadata,
			author_user_id = EXCLUDED.author_user_id, author_key_id = EXCLUDED.author_key_id,
			promoted_from = EXCLUDED.promoted_from, updated_at = now()
		RETURNING *, old.id IS NOT NULL AS replaced)
	SELECT ` + selectCols + `, m.replaced FROM mem m JOIN sc s ON s.id = m.scope_id` + scopeJoins

// Create writes a memory into an explicitly chosen layer. If the memory has
// a key that already exists in that exact scope, it is updated instead.
func (s *Store) Create(ctx context.Context, p *Principal, in NewMemory) (*Memory, error) {
	return s.create(ctx, p, in, nil)
}

// create writes in as the caller's own memory; from is the memory a promote copies.
func (s *Store) create(ctx context.Context, p *Principal, in NewMemory, from *source) (*Memory, error) {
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
	w, err := s.resolveWorkspace(ctx, p, in.Workspace)
	if err != nil {
		return nil, err
	}
	t, err := s.writeTarget(ctx, p, in.Layer, w, in.Org)
	if err != nil {
		return nil, err
	}
	var fromID, fromScope *string
	if from != nil {
		fromID, fromScope = &from.id, &from.scopeID
	}
	write := func(q rowQuerier) (*Memory, error) {
		var replaced bool
		m, err := scanMemory(q.QueryRow(ctx, insertMemory, t.kind, t.orgID, t.wsID, t.userID, userOf(p), p.KeyID,
			key, in.Content, tags, []byte(in.Metadata), fromID, fromScope), false, &replaced)
		switch {
		case from != nil && errors.Is(err, apperr.ErrNotFound): // the source's own scope
			return nil, invalid("the memory is already in that layer", field("layer", "same_scope"))
		case from != nil && pgCode(err) == "23503": // the source was deleted meanwhile
			return nil, errMemoryNotFound
		case err != nil:
			return nil, err
		}
		m.Replaced = &replaced
		return m, nil
	}
	if w == nil || !w.personal || w.id != "" {
		return write(s.pool)
	}
	// The first write into a personal workspace creates it, in the same transaction.
	var m *Memory
	err = s.changeAccess(ctx, func(tx pgx.Tx) (string, error) {
		id, created, err := personalWorkspace(ctx, tx, p.UserID, strings.TrimPrefix(w.path, "~/"))
		if err != nil {
			return "", err
		}
		if t.kind == "user_workspace" {
			t.wsID = id
		}
		if m, err = write(tx); err != nil || !created {
			return "", err
		}
		return p.UserID, nil
	})
	if err != nil {
		return nil, err
	}
	s.cache.evict(p.UserID) // found rather than created: only this process's cache was stale
	return m, nil
}

// Get returns a memory the caller can reach from any context.
func (s *Store) Get(ctx context.Context, p *Principal, id string) (*Memory, error) {
	return s.get(ctx, p, id, "")
}

// get is Get, also selecting cols into extra.
func (s *Store) get(ctx context.Context, p *Principal, id, cols string, extra ...any) (*Memory, error) {
	if !isUUID(id) {
		return nil, errMemoryNotFound
	}
	ss, err := s.reachable(ctx, p, false)
	if err != nil {
		return nil, err
	}
	args := []any{id}
	return scanMemory(s.pool.QueryRow(ctx,
		`SELECT `+selectCols+cols+fromJoins+` WHERE m.id = $1::uuid AND `+ss.where(&args), args...), false, extra...)
}

// Update changes a memory the caller may write; content, key, tags, metadata.
func (s *Store) Update(ctx context.Context, p *Principal, id string, patch Patch) (*Memory, error) {
	if !isUUID(id) {
		return nil, errMemoryNotFound
	}
	ss, err := s.reachable(ctx, p, true)
	if err != nil {
		return nil, err
	}
	m, err := s.update(ctx, id, patch, ss)
	return m, s.notWritable(ctx, p, id, err)
}

// notWritable turns "not found among writable" into forbidden when the
// caller can at least read the memory, so agents get a useful error.
func (s *Store) notWritable(ctx context.Context, p *Principal, id string, err error) error {
	if !errors.Is(err, apperr.ErrNotFound) {
		return err
	}
	_, gerr := s.Get(ctx, p, id)
	if gerr == nil {
		return forbidden("you can read this memory but not change it", reason("read_only"))
	}
	return gerr
}

func (s *Store) update(ctx context.Context, id string, patch Patch, ss scopeSet) (*Memory, error) {
	args, err := patchArgs(patch)
	if err != nil {
		return nil, err
	}
	args = append([]any{id}, args...)
	m, err := scanMemory(s.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE memories m SET
				content    = COALESCE($2, m.content),
				key        = CASE WHEN $3::bool THEN NULLIF($4, '') ELSE m.key END,
				tags       = COALESCE($5::text[], m.tags),
				metadata   = COALESCE($6::jsonb, m.metadata),
				updated_at = now()
			WHERE m.id = $1::uuid AND m.scope_id IN (SELECT s.id FROM scopes s WHERE `+ss.where(&args)+`)
			RETURNING m.*)
		SELECT `+selectCols+` FROM upd m JOIN scopes s ON s.id = m.scope_id`+scopeJoins, args...), false)
	if isUniqueViolation(err) {
		return nil, invalid("another memory in this scope already has that key", field("key", "taken"))
	}
	return m, err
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
		return errMemoryNotFound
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
		return s.notWritable(ctx, p, id, errMemoryNotFound)
	}
	return nil
}

// Promote copies a memory the caller can read into another layer it may
// write (typically up: user@workspace → workspace). The original stays; the
// copy is the caller's, and names the memory it came from.
func (s *Store) Promote(ctx context.Context, p *Principal, id, layer, workspace, org string) (*Memory, error) {
	var from source
	m, err := s.get(ctx, p, id, `, m.scope_id::text`, &from.scopeID)
	if err != nil {
		return nil, err
	}
	from.id = m.ID
	in := NewMemory{Content: m.Content, Layer: layer, Workspace: workspace, Org: org, Tags: m.Tags,
		Metadata: m.Metadata}
	if m.Key != nil {
		in.Key = *m.Key
	}
	return s.create(ctx, p, in, &from)
}
