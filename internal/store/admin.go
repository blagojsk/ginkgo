package store

// Admin queries for the management UI. They deliberately do NOT reuse the
// agent access predicate: the admin sees every space and both segments.
// Nothing outside /admin/api may call these.

import (
	"context"
	"strconv"
	"strings"
	"time"
)

type AdminMemory struct {
	Memory
	AgentName string `json:"agent_name"`
	SpaceID   string `json:"space_id"`
	SpaceName string `json:"space_name"`
}

type AdminFilter struct {
	ID         string
	SpaceID    string
	AgentID    string
	Visibility string
	Tag        string
	Text       string
	Limit      int
	Before     string
}

const adminCols = `m.id::text, m.owner_id::text, m.visibility, m.content, m.tags, m.metadata, m.created_at, m.updated_at,
	a.name, s.id::text, s.name`

const adminFrom = ` FROM memories m JOIN agents a ON a.id = m.owner_id JOIN spaces s ON s.id = m.space_id`

func (f AdminFilter) where() (string, []any, error) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "$?", "$"+strconv.Itoa(len(args))))
	}
	if f.ID != "" {
		if !isUUID(f.ID) {
			return "", nil, ErrNotFound
		}
		add("m.id = $?::uuid", f.ID)
	}
	if f.SpaceID != "" {
		if !isUUID(f.SpaceID) {
			return "", nil, invalid("bad space id")
		}
		add("m.space_id = $?::uuid", f.SpaceID)
	}
	if f.AgentID != "" {
		if !isUUID(f.AgentID) {
			return "", nil, invalid("bad agent id")
		}
		add("m.owner_id = $?::uuid", f.AgentID)
	}
	switch f.Visibility {
	case "":
	case Private, Public:
		add("m.visibility = $?", f.Visibility)
	default:
		return "", nil, invalid("visibility must be 'private' or 'public'")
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
	if len(conds) == 0 {
		return "TRUE", args, nil
	}
	return strings.Join(conds, " AND "), args, nil
}

func (s *Store) AdminList(ctx context.Context, f AdminFilter) ([]*AdminMemory, error) {
	where, args, err := f.where()
	if err != nil {
		return nil, err
	}
	order := "m.id DESC"
	if terms := tsTerms(f.Text); terms != "" {
		args = append(args, terms)
		n := strconv.Itoa(len(args))
		where += " AND m.tsv @@ to_tsquery('english', $" + n + ")"
		order = "ts_rank_cd(m.tsv, to_tsquery('english', $" + n + "), 32) DESC, m.id DESC"
	}
	args = append(args, limit(f.Limit))
	rows, err := s.pool.Query(ctx, `SELECT `+adminCols+adminFrom+` WHERE `+where+` ORDER BY `+order+` LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AdminMemory{}
	for rows.Next() {
		var m AdminMemory
		var meta []byte
		if err := rows.Scan(&m.ID, &m.OwnerID, &m.Visibility, &m.Content, &m.Tags, &meta, &m.CreatedAt, &m.UpdatedAt,
			&m.AgentName, &m.SpaceID, &m.SpaceName); err != nil {
			return nil, err
		}
		m.Metadata = meta
		if m.Tags == nil {
			m.Tags = []string{}
		}
		out = append(out, &m)
	}
	return out, rows.Err()
}

func (s *Store) AdminGet(ctx context.Context, id string) (*AdminMemory, error) {
	ms, err := s.AdminList(ctx, AdminFilter{ID: id, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(ms) == 0 {
		return nil, ErrNotFound
	}
	return ms[0], nil
}

func (s *Store) AdminUpdate(ctx context.Context, id string, p Patch) (*Memory, error) {
	if !isUUID(id) {
		return nil, ErrNotFound
	}
	args, err := patchArgs(p)
	if err != nil {
		return nil, err
	}
	return scan(s.pool.QueryRow(ctx, updateSQL+` RETURNING `+cols, append([]any{id}, args...)...), false)
}

func (s *Store) AdminDelete(ctx context.Context, id string) error {
	if !isUUID(id) {
		return ErrNotFound
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM memories WHERE id = $1::uuid`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- overview --------------------------------------------------------------

type Stats struct {
	Spaces        int64      `json:"spaces"`
	AgentsActive  int64      `json:"agents_active"`
	AgentsRevoked int64      `json:"agents_revoked"`
	Memories      int64      `json:"memories"`
	Private       int64      `json:"private"`
	Public        int64      `json:"public"`
	Last24h       int64      `json:"last_24h"`
	Daily         []DayCount `json:"daily"`
	TopTags       []TagCount `json:"top_tags"`
}

type DayCount struct {
	Day     string `json:"day"`
	Private int64  `json:"private"`
	Public  int64  `json:"public"`
}

type TagCount struct {
	Tag   string `json:"tag"`
	Count int64  `json:"count"`
}

// Stats summarises one space ("" = all) with a zero-filled daily series.
func (s *Store) Stats(ctx context.Context, spaceID string, days int) (*Stats, error) {
	if spaceID != "" && !isUUID(spaceID) {
		return nil, invalid("bad space id")
	}
	var sp any
	if spaceID != "" {
		sp = spaceID
	}
	days = max(7, min(days, 365))
	st := &Stats{Daily: []DayCount{}, TopTags: []TagCount{}}

	err := s.pool.QueryRow(ctx, `
		SELECT
		  (SELECT count(*) FROM spaces WHERE $1::uuid IS NULL OR id = $1::uuid),
		  (SELECT count(*) FROM agents WHERE revoked_at IS NULL AND ($1::uuid IS NULL OR space_id = $1::uuid)),
		  (SELECT count(*) FROM agents WHERE revoked_at IS NOT NULL AND ($1::uuid IS NULL OR space_id = $1::uuid)),
		  count(*),
		  count(*) FILTER (WHERE visibility = 'private'),
		  count(*) FILTER (WHERE visibility = 'public'),
		  count(*) FILTER (WHERE created_at > now() - interval '24 hours')
		FROM memories WHERE $1::uuid IS NULL OR space_id = $1::uuid`, sp).
		Scan(&st.Spaces, &st.AgentsActive, &st.AgentsRevoked, &st.Memories, &st.Private, &st.Public, &st.Last24h)
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT to_char(d, 'YYYY-MM-DD'),
		       count(m.id) FILTER (WHERE m.visibility = 'private'),
		       count(m.id) FILTER (WHERE m.visibility = 'public')
		FROM generate_series(current_date - ($2::int - 1), current_date, interval '1 day') d
		LEFT JOIN memories m ON m.created_at >= d AND m.created_at < d + interval '1 day'
		                    AND ($1::uuid IS NULL OR m.space_id = $1::uuid)
		GROUP BY d ORDER BY d`, sp, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d DayCount
		if err := rows.Scan(&d.Day, &d.Private, &d.Public); err != nil {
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
		SELECT t, count(*) FROM memories, unnest(tags) t
		WHERE $1::uuid IS NULL OR space_id = $1::uuid
		GROUP BY t ORDER BY count(*) DESC, t LIMIT 12`, sp)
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

type SpaceRow struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Created  time.Time `json:"created_at"`
	Agents   int64     `json:"agents"`
	Memories int64     `json:"memories"`
	Public   int64     `json:"public"`
}

func (s *Store) Spaces(ctx context.Context) ([]SpaceRow, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT s.id::text, s.name, s.created_at,
		       (SELECT count(*) FROM agents a WHERE a.space_id = s.id AND a.revoked_at IS NULL),
		       (SELECT count(*) FROM memories m WHERE m.space_id = s.id),
		       (SELECT count(*) FROM memories m WHERE m.space_id = s.id AND m.visibility = 'public')
		FROM spaces s ORDER BY s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpaceRow{}
	for rows.Next() {
		var r SpaceRow
		if err := rows.Scan(&r.ID, &r.Name, &r.Created, &r.Agents, &r.Memories, &r.Public); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) CreateSpace(ctx context.Context, name string) (*SpaceRow, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 128 {
		return nil, invalid("space name must be 1-128 characters")
	}
	var r SpaceRow
	err := s.pool.QueryRow(ctx, `INSERT INTO spaces (name) VALUES ($1)
		ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id::text, name, created_at`, name).Scan(&r.ID, &r.Name, &r.Created)
	return &r, err
}

// --- graph -----------------------------------------------------------------

// Graph is a bipartite memory↔tag graph: tags are hubs, memories are leaves.
// Linking memories to each other by shared tags would be quadratic and
// unreadable, so we don't.
type Graph struct {
	Memories  []GraphMemory `json:"memories"`
	Tags      []TagCount    `json:"tags"`
	Truncated bool          `json:"truncated"`
}

type GraphMemory struct {
	ID         string    `json:"id"`
	Snippet    string    `json:"snippet"`
	Visibility string    `json:"visibility"`
	AgentName  string    `json:"agent_name"`
	SpaceName  string    `json:"space_name"`
	Tags       []string  `json:"tags"`
	CreatedAt  time.Time `json:"created_at"`
}

func (s *Store) Graph(ctx context.Context, f AdminFilter, n int) (*Graph, error) {
	n = max(10, min(n, 600))
	where, args, err := f.where()
	if err != nil {
		return nil, err
	}
	args = append(args, n+1)
	rows, err := s.pool.Query(ctx, `
		SELECT m.id::text, left(m.content, 160), m.visibility, a.name, s.name, m.tags, m.created_at`+adminFrom+`
		WHERE `+where+` ORDER BY m.id DESC LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	g := &Graph{Memories: []GraphMemory{}, Tags: []TagCount{}}
	counts := map[string]int64{}
	for rows.Next() {
		var m GraphMemory
		if err := rows.Scan(&m.ID, &m.Snippet, &m.Visibility, &m.AgentName, &m.SpaceName, &m.Tags, &m.CreatedAt); err != nil {
			return nil, err
		}
		if len(g.Memories) == n {
			g.Truncated = true
			break
		}
		if m.Tags == nil {
			m.Tags = []string{}
		}
		for _, t := range m.Tags {
			counts[t]++
		}
		g.Memories = append(g.Memories, m)
	}
	for t, c := range counts {
		g.Tags = append(g.Tags, TagCount{Tag: t, Count: c})
	}
	return g, rows.Err()
}
