package store

// Operator queries for the management UI (decision B1): the operator can read
// and edit the shared layers (org, workspace) and sees only counts for the
// personal layers (user, user@workspace). Every content query here is
// constrained to shared scope kinds; nothing else may call it.

import (
	"context"
	"strconv"
	"strings"
	"time"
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
		return "", nil, invalid("operators can browse the org and workspace layers only")
	}
	if t := strings.ToLower(strings.TrimSpace(f.Tag)); t != "" {
		add("m.tags @> ARRAY[$?::text]", t)
	}
	if f.Before != "" {
		if !isUUID(f.Before) {
			return "", nil, invalid("bad cursor")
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
	return s.query(ctx, `SELECT `+selectCols+fromJoins+` WHERE `+where+` ORDER BY `+order+` LIMIT $`+itoa(len(args)), args, false)
}

func (s *Store) SharedGet(ctx context.Context, id string) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	return scanMemory(s.pool.QueryRow(ctx, `SELECT `+selectCols+fromJoins+` WHERE m.id = $1::uuid AND `+sharedOnly, id), false)
}

func (s *Store) SharedUpdate(ctx context.Context, id string, p Patch) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	return s.update(ctx, id, p, &scopeSet{shared: true})
}

func (s *Store) SharedDelete(ctx context.Context, id string) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM memories m USING scopes s WHERE m.id = $1::uuid AND s.id = m.scope_id AND `+sharedOnly, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- overview --------------------------------------------------------------

type LayerCounts struct {
	Org           int64 `json:"org"`
	User          int64 `json:"user"`
	Workspace     int64 `json:"workspace"`
	UserWorkspace int64 `json:"user_workspace"`
}

type DayCount struct {
	Day string `json:"day"`
	LayerCounts
}

type TagCount struct {
	Tag   string `json:"tag"`
	Count int64  `json:"count"`
}

type Stats struct {
	Orgs       int64       `json:"orgs"`
	Users      int64       `json:"users"`
	Workspaces int64       `json:"workspaces"`
	Keys       int64       `json:"keys_active"`
	Memories   int64       `json:"memories"`
	Last24h    int64       `json:"last_24h"`
	Layers     LayerCounts `json:"layers"`
	Daily      []DayCount  `json:"daily"`
	TopTags    []TagCount  `json:"top_tags"` // shared layers only
}

// orgFilter limits counts to one org: its layer, its workspaces, and the
// personal layers inside its workspaces. ($1 = org slug or NULL)
const orgFilter = `($1::text IS NULL OR coalesce(o.slug, wo.slug) = $1)`
const statsFrom = ` FROM memories m JOIN scopes s ON s.id = m.scope_id
	LEFT JOIN orgs o ON o.id = s.org_id
	LEFT JOIN workspaces w ON w.id = s.workspace_id
	LEFT JOIN orgs wo ON wo.id = w.org_id`

func (s *Store) Stats(ctx context.Context, org string, days int) (*Stats, error) {
	var of any
	if org != "" {
		of = strings.ToLower(org)
	}
	days = max(7, min(days, 365))
	st := &Stats{Daily: []DayCount{}, TopTags: []TagCount{}}
	err := s.pool.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM orgs WHERE $1::text IS NULL OR slug = $1),
		  (SELECT count(*) FROM users u WHERE $1::text IS NULL OR EXISTS (
		      SELECT 1 FROM org_members m JOIN orgs x ON x.id = m.org_id WHERE m.user_id = u.id AND x.slug = $1)),
		  (SELECT count(*) FROM workspaces w LEFT JOIN orgs x ON x.id = w.org_id WHERE $1::text IS NULL OR x.slug = $1),
		  (SELECT count(*) FROM api_keys k LEFT JOIN orgs x ON x.id = k.org_id WHERE k.revoked_at IS NULL AND ($1::text IS NULL OR x.slug = $1)),
		  count(*),
		  count(*) FILTER (WHERE m.created_at > now() - interval '24 hours'),
		  count(*) FILTER (WHERE s.kind = 'org'),
		  count(*) FILTER (WHERE s.kind = 'user'),
		  count(*) FILTER (WHERE s.kind = 'workspace'),
		  count(*) FILTER (WHERE s.kind = 'user_workspace')`+statsFrom+` WHERE `+orgFilter, of).
		Scan(&st.Orgs, &st.Users, &st.Workspaces, &st.Keys, &st.Memories, &st.Last24h,
			&st.Layers.Org, &st.Layers.User, &st.Layers.Workspace, &st.Layers.UserWorkspace)
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		WITH x AS (SELECT m.created_at, s.kind`+statsFrom+` WHERE `+orgFilter+`)
		SELECT to_char(d, 'YYYY-MM-DD'),
		       count(x.kind) FILTER (WHERE x.kind = 'org'),
		       count(x.kind) FILTER (WHERE x.kind = 'user'),
		       count(x.kind) FILTER (WHERE x.kind = 'workspace'),
		       count(x.kind) FILTER (WHERE x.kind = 'user_workspace')
		FROM generate_series(current_date - ($2::int - 1), current_date, interval '1 day') d
		LEFT JOIN x ON x.created_at >= d AND x.created_at < d + interval '1 day'
		GROUP BY d ORDER BY d`, of, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d DayCount
		if err := rows.Scan(&d.Day, &d.Org, &d.User, &d.Workspace, &d.UserWorkspace); err != nil {
			rows.Close()
			return nil, err
		}
		st.Daily = append(st.Daily, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = s.pool.Query(ctx, `
		SELECT t, count(*)`+statsFrom+`, unnest(m.tags) t
		WHERE `+sharedOnly+` AND `+orgFilter+`
		GROUP BY t ORDER BY count(*) DESC, t LIMIT 12`, of)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t TagCount
		if err := rows.Scan(&t.Tag, &t.Count); err != nil {
			return nil, err
		}
		st.TopTags = append(st.TopTags, t)
	}
	return st, rows.Err()
}

// --- graph -----------------------------------------------------------------

// Graph is a bipartite memory↔tag graph over the shared layers: tags are
// hubs, memories are leaves.
type Graph struct {
	Memories  []GraphMemory `json:"memories"`
	Tags      []TagCount    `json:"tags"`
	Truncated bool          `json:"truncated"`
}

type GraphMemory struct {
	ID        string    `json:"id"`
	Snippet   string    `json:"snippet"`
	Layer     string    `json:"layer"`
	Scope     string    `json:"scope"`
	Tags      []string  `json:"tags"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Store) Graph(ctx context.Context, f OperatorFilter, n int) (*Graph, error) {
	n = max(10, min(n, 600))
	f.Before, f.Text = "", ""
	where, args, err := f.where()
	if err != nil {
		return nil, err
	}
	args = append(args, n+1)
	ms, err := s.query(ctx, `SELECT `+selectCols+fromJoins+` WHERE `+where+` ORDER BY m.id DESC LIMIT $`+itoa(len(args)), args, false)
	if err != nil {
		return nil, err
	}
	g := &Graph{Memories: []GraphMemory{}, Tags: []TagCount{}}
	if len(ms) > n {
		ms, g.Truncated = ms[:n], true
	}
	counts := map[string]int64{}
	for _, m := range ms {
		snip := m.Content
		if r := []rune(snip); len(r) > 160 {
			snip = string(r[:160])
		}
		g.Memories = append(g.Memories, GraphMemory{ID: m.ID, Snippet: snip, Layer: m.Layer, Scope: m.Scope, Tags: m.Tags, CreatedAt: m.CreatedAt})
		for _, t := range m.Tags {
			counts[t]++
		}
	}
	for t, c := range counts {
		g.Tags = append(g.Tags, TagCount{Tag: t, Count: c})
	}
	return g, nil
}
