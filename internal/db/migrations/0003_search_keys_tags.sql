-- Search also matches a memory's key and tags, and the words inside dotted, slashed or hyphenated names
-- (run.sh, code-style.indent, memory.example.com). The parser keeps those names as single tokens, and no
-- query can name one: queries are split into plain words. Key words weigh most, then tags, then content.
-- Code from before this migration keeps working: the column and its index stay as they are.
-- Rewrites memories and rebuilds its search index under an exclusive lock, held for the whole rewrite.
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION ginkgo_search_words(t text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    RETURN regexp_replace(t, '[./_:@-]+', ' ', 'g');

-- array_to_string is only STABLE in general, but immutable on text[], which a generated column needs.
CREATE OR REPLACE FUNCTION ginkgo_tags_text(tags text[]) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    RETURN array_to_string(tags, ' ');

ALTER TABLE memories ALTER COLUMN tsv SET EXPRESSION AS (
    setweight(to_tsvector('english', ginkgo_search_words(coalesce(key, ''))), 'B') ||
    setweight(to_tsvector('english', ginkgo_search_words(ginkgo_tags_text(tags))), 'C') ||
    to_tsvector('english', ginkgo_search_words(content)));
