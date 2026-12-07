package store

// Operator queries for the management UI (decision B1): the operator can read
// and edit the shared layers (org, workspace) and sees only counts for the
// personal layers (user, user@workspace). Every content query here is
// constrained to shared scope kinds; nothing else may call it.

import (
	"context"
	"strconv"
	"strings"
)

const sharedOnly = `s.kind IN ('org', 'workspace')`

type OperatorFilter struct {
	Org       string // slug
	Workspace string // org/slug
	Layer     string // org | workspace
	Tag       string
	Text      string
	Limit     int
	Before    string
}

func (f OperatorFilter) where() (string, []any, error) {
	conds := []string{sharedOnly}
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "$?", "$"+strconv.Itoa(len(args))))
	}
	if f.Org != "" {
		add("coalesce(o.slug, wo.slug) = $?", strings.ToLower(f.Org))
	}
	if f.Workspace != "" {
		org, slug, err := splitPath(f.Workspace)
		if err != nil {
			return "", nil, err
		}
		add("wo.slug = $?", org)
		add("w.slug = $?", slug)
	}
	switch f.Layer {
	case "":
	case LayerOrg, LayerWorkspace:
		add("s.kind = $?", layerKind[f.Layer])
	default:
		return "", nil, invalid("operators can browse the org and workspace layers only",
			field("layer", "not_allowed"))
	}
	if t := strings.ToLower(strings.TrimSpace(f.Tag)); t != "" {
		add("m.tags @> ARRAY[$?::text]", t)
	}
	if f.Before != "" {
		if !isUUID(f.Before) {
			return "", nil, invalid("bad cursor", field("before", "malformed"))
		}
		add("m.id < $?::uuid", f.Before)
	}
	return strings.Join(conds, " AND "), args, nil
}

func (s *Store) SharedList(ctx context.Context, f OperatorFilter) ([]*Memory, error) {
	where, args, err := f.where()
	if err != nil {
		return nil, err
	}
	order := "m.id DESC"
	if terms := tsTerms(f.Text); terms != "" {
		args = append(args, terms)
		n := itoa(len(args))
		where += " AND m.tsv @@ to_tsquery('english', $" + n + ")"
		order = "ts_rank_cd(m.tsv, to_tsquery('english', $" + n + "), 32) DESC, m.id DESC"
	}
	args = append(args, limit(f.Limit))
	return s.queryMemories(ctx, `SELECT `+selectCols+fromJoins+` WHERE `+where+` ORDER BY `+order+
		` LIMIT $`+itoa(len(args)), args, false)
}

func (s *Store) SharedGet(ctx context.Context, id string) (*Memory, error) {
	if !isUUID(id) {
		return nil, errMemoryNotFound
	}
	return scanMemory(s.pool.QueryRow(ctx,
		`SELECT `+selectCols+fromJoins+` WHERE m.id = $1::uuid AND `+sharedOnly, id), false)
}

func (s *Store) SharedUpdate(ctx context.Context, id string, p Patch) (*Memory, error) {
	if !isUUID(id) {
		return nil, errMemoryNotFound
	}
	return s.update(ctx, id, p, scopeSet{shared: true})
}

func (s *Store) SharedDelete(ctx context.Context, id string) error {
	if !isUUID(id) {
		return errMemoryNotFound
	}
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM memories m USING scopes s WHERE m.id = $1::uuid AND s.id = m.scope_id AND `+sharedOnly, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errMemoryNotFound
	}
	return nil
}
