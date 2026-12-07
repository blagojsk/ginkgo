package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// authorship says whose memory a write is: the writer's own, or for a
// promoted copy the original author's, with the promoter recorded.
type authorship struct{ user, key, promotedByUser, promotedByKey *string }

func userOf(p *Principal) *string {
	if p.isUser() {
		return &p.UserID
	}
	return nil
}

// Create writes a memory into an explicitly chosen layer. If the memory has
// a key that already exists in that exact scope, it is updated instead.
func (s *Store) Create(ctx context.Context, p *Principal, in NewMemory) (*Memory, error) {
	return s.create(ctx, p, in, authorship{user: userOf(p), key: &p.KeyID})
}

func (s *Store) create(ctx context.Context, p *Principal, in NewMemory, a authorship) (*Memory, error) {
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
	var (
		id       string
		replaced bool
	)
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
		INSERT INTO memories (scope_id, author_user_id, author_key_id, promoted_by_user_id, promoted_by_key_id,
			key, content, tags, metadata)
		SELECT id, $5::uuid, $6::uuid, $7::uuid, $8::uuid, $9, $10, $11, $12 FROM sc
		ON CONFLICT (scope_id, key) WHERE key IS NOT NULL DO UPDATE SET
			content = EXCLUDED.content, tags = EXCLUDED.tags, metadata = EXCLUDED.metadata,
			author_user_id = EXCLUDED.author_user_id, author_key_id = EXCLUDED.author_key_id,
			promoted_by_user_id = EXCLUDED.promoted_by_user_id, promoted_by_key_id = EXCLUDED.promoted_by_key_id,
			updated_at = now()
		RETURNING id::text, old.id IS NOT NULL`,
			t.kind, t.orgID, t.wsID, t.userID, a.user, a.key, a.promotedByUser, a.promotedByKey,
			key, in.Content, tags, []byte(in.Metadata)).Scan(&id, &replaced)
		// Two first writes racing to create a scope: the loser's snapshot
		// sees neither its insert nor the winner's row. Once more fixes it.
		if !errors.Is(err, pgx.ErrNoRows) || attempt > 0 {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	m, err := s.byID(ctx, id)
	if err != nil {
		return nil, err
	}
	m.Replaced = &replaced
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
	var got string
	err = s.pool.QueryRow(ctx, `
		UPDATE memories m SET
			content    = COALESCE($2, m.content),
			key        = CASE WHEN $3::bool THEN NULLIF($4, '') ELSE m.key END,
			tags       = COALESCE($5::text[], m.tags),
			metadata   = COALESCE($6::jsonb, m.metadata),
			updated_at = now()
		WHERE m.id = $1::uuid AND m.scope_id IN (SELECT s.id FROM scopes s WHERE `+ss.where(&args)+`)
		RETURNING m.id::text`, args...).Scan(&got)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, errMemoryNotFound
	case isUniqueViolation(err):
		return nil, invalid("another memory in this scope already has that key", field("key", "taken"))
	case err != nil:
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
// write (typically up: user@workspace → workspace). The original stays, and
// the copy keeps its author.
func (s *Store) Promote(ctx context.Context, p *Principal, id, layer, workspace, org string) (*Memory, error) {
	a := authorship{promotedByUser: userOf(p), promotedByKey: &p.KeyID}
	m, err := s.get(ctx, p, id, `, m.author_user_id::text, m.author_key_id::text`, &a.user, &a.key)
	if err != nil {
		return nil, err
	}
	in := NewMemory{Content: m.Content, Layer: layer, Workspace: workspace, Org: org, Tags: m.Tags,
		Metadata: m.Metadata}
	if m.Key != nil {
		in.Key = *m.Key
	}
	return s.create(ctx, p, in, a)
}
