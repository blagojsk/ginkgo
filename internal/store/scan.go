package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// selectCols describes a memory and its scope; scanMemory reads them.
const selectCols = `m.id::text, s.kind, coalesce(o.slug, wo.slug, ''), coalesce(w.slug, ''),
	w.owner_user_id IS NOT NULL, coalesce(u.handle, ''), m.key, m.content, m.tags, m.metadata,
	coalesce(au.handle, ak.name, ''), coalesce(pu.handle, pk.name, ''), m.created_at, m.updated_at, ` +
	precedenceSQL

const fromJoins = ` FROM memories m
	JOIN scopes s ON s.id = m.scope_id
	LEFT JOIN orgs o ON o.id = s.org_id
	LEFT JOIN workspaces w ON w.id = s.workspace_id
	LEFT JOIN orgs wo ON wo.id = w.org_id
	LEFT JOIN users u ON u.id = s.user_id
	LEFT JOIN users au ON au.id = m.author_user_id
	LEFT JOIN api_keys ak ON ak.id = m.author_key_id AND m.author_user_id IS NULL
	LEFT JOIN users pu ON pu.id = m.promoted_by_user_id
	LEFT JOIN api_keys pk ON pk.id = m.promoted_by_key_id AND m.promoted_by_user_id IS NULL`

// joinsOn is fromJoins for a query that names memories m in a JOIN ... ON.
var joinsOn = strings.TrimPrefix(fromJoins, " FROM ")

// scanMemory reads selectCols, then the score if withScore, then extra.
func scanMemory(row pgx.Row, withScore bool, extra ...any) (*Memory, error) {
	var m Memory
	var kind, orgSlug, wsSlug, handle string
	var personal bool
	var meta []byte
	dest := []any{&m.ID, &kind, &orgSlug, &wsSlug, &personal, &handle, &m.Key, &m.Content, &m.Tags, &meta,
		&m.Author, &m.PromotedBy, &m.CreatedAt, &m.UpdatedAt, &m.Precedence}
	if withScore {
		m.Score = new(float64)
		dest = append(dest, m.Score)
	}
	dest = append(dest, extra...)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errMemoryNotFound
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

func (s *Store) queryMemories(ctx context.Context, sql string, args []any, withScore bool) ([]*Memory, error) {
	return collect(ctx, s.pool, func(r pgx.CollectableRow) (*Memory, error) { return scanMemory(r, withScore) },
		sql, args...)
}

func (s *Store) byID(ctx context.Context, id string) (*Memory, error) {
	return scanMemory(s.pool.QueryRow(ctx, `SELECT `+selectCols+fromJoins+` WHERE m.id = $1::uuid`, id), false)
}
