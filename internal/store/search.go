package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// Search ranks by full-text relevance over content, key and tags (any query
// term may match, English stemming, key words weigh most) with a small boost per layer of precedence, falls back to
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
	if terms := tsTerms(q.Text); terms == "" {
		ms, err = s.newest(ctx, scopeWhere, memWhere, args, q.Before, lim)
	} else {
		// ts_rank, not ts_rank_cd: on an OR-query cover density scores every
		// occurrence alike, so one word repeated outranks more of the query.
		ms, err = s.ranked(ctx, scopeWhere, memWhere, args,
			`m.tsv @@ to_tsquery('english', $T)`, `ts_rank(m.tsv, to_tsquery('english', $T), 32)`, terms, lim)
		if err == nil && len(ms) == 0 {
			ms, err = s.ranked(ctx, scopeWhere, memWhere, args,
				`$T <% m.content`, `word_similarity($T, m.content)`, q.Text, lim)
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
		if w, err = s.resolveWorkspace(ctx, p, q.Workspace); err == nil {
			ss, err = s.readable(ctx, p, w)
		}
	}
	if err != nil || len(q.Layers) == 0 {
		return ss, err
	}
	want := map[string]bool{}
	for _, l := range q.Layers {
		if _, ok := layerKind[l]; !ok {
			return ss, invalid("unknown layer "+strconv.Quote(l),
				apperr.Details{"field": "layers", "reason": "unknown", "value": l})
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

// newest walks each visible scope's (scope_id, id DESC) index, then joins the
// descriptive columns for the winners alone.
func (s *Store) newest(ctx context.Context, scopeWhere, memWhere string, args []any, before string, lim int) (
	[]*Memory, error) {
	if before != "" {
		if !isUUID(before) {
			return nil, invalid("before must be a memory id", field("before", "malformed"))
		}
		args = append(args, before)
		memWhere += ` AND m.id < $` + itoa(len(args)) + `::uuid`
	}
	args = append(args, lim)
	l := `$` + itoa(len(args))
	return s.queryMemories(ctx, `
		WITH hit AS (
			SELECT m.id FROM scopes s CROSS JOIN LATERAL (
				SELECT m.id FROM memories m WHERE m.scope_id = s.id AND `+memWhere+` ORDER BY m.id DESC LIMIT `+l+`) m
			WHERE `+scopeWhere+` ORDER BY m.id DESC LIMIT `+l+`)
		SELECT `+selectCols+` FROM hit JOIN `+joinsOn+` ON m.id = hit.id
		ORDER BY m.id DESC`, args, false)
}

// ranked returns the best matches by relevance × a small precedence boost,
// picking the top ids from memories and scopes alone before joining the rest.
// $T in match/score is replaced by the search-term parameter.
func (s *Store) ranked(ctx context.Context, scopeWhere, memWhere string, args []any, match, score string,
	term any, lim int) ([]*Memory, error) {
	args = append(slices.Clone(args), term, lim)
	t, l := `$`+itoa(len(args)-1), `$`+itoa(len(args))
	match, score = strings.ReplaceAll(match, "$T", t), strings.ReplaceAll(score, "$T", t)
	return s.queryMemories(ctx, `
		WITH hit AS (
			SELECT m.id, (`+score+` * (1 + 0.1 * `+precedenceSQL+`))::float8 AS score
			FROM memories m JOIN scopes s ON s.id = m.scope_id
			WHERE `+scopeWhere+` AND `+memWhere+` AND `+match+`
			ORDER BY score DESC, m.id DESC LIMIT `+l+`)
		SELECT `+selectCols+`, hit.score FROM hit JOIN `+joinsOn+` ON m.id = hit.id
		ORDER BY hit.score DESC, m.id DESC`, args, true)
}

// applyOverrides enforces precedence for keyed memories: among memories the
// caller can see with the same key, only the most specific layer's survives.
// A matching memory that is overridden is replaced by its override, even if
// the override itself didn't match the query.
func (s *Store) applyOverrides(ctx context.Context, ss scopeSet, ms []*Memory, includeShadowed bool) (
	[]*Memory, error) {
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
	all, err := s.queryMemories(ctx, `SELECT `+selectCols+fromJoins+` WHERE m.key = ANY($1::text[]) AND `+
		ss.where(&args)+` ORDER BY m.key, `+precedenceSQL+` DESC`, args, false)
	if err != nil {
		return nil, err
	}
	byKey := map[string][]*Memory{} // each sorted by precedence, highest first
	for _, m := range all {
		byKey[*m.Key] = append(byKey[*m.Key], m)
	}
	out := make([]*Memory, 0, len(ms))
	seen := map[string]bool{}
	push := func(m Memory) {
		if !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, &m)
		}
	}
	below := func(chain []*Memory, prec int) (n int) {
		for _, other := range chain {
			if other.Precedence < prec {
				n++
			}
		}
		return n
	}
	for _, m := range ms {
		if m.Key == nil {
			push(*m)
			continue
		}
		// A memory is overridden only by a strictly higher layer; memories
		// at the same precedence (two orgs, say) don't shadow each other.
		chain := byKey[*m.Key]
		if len(chain) == 0 || chain[0].Precedence <= m.Precedence {
			c := *m
			c.Shadows = below(chain, m.Precedence)
			push(c)
			continue
		}
		top := chain[0].Precedence
		for _, winner := range chain {
			if winner.Precedence != top {
				break
			}
			w := *winner
			w.Score = m.Score
			w.Shadows = below(chain, top)
			push(w)
		}
		if includeShadowed {
			for _, lower := range chain {
				if lower.Precedence < top {
					l := *lower
					l.OverriddenBy = chain[0].ID
					push(l)
				}
			}
		}
	}
	return out, nil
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
