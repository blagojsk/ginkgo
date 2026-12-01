-- Extensions (vector, pg_trgm) are created by deploy/provision.sh as the
-- postgres superuser; the app role is not expected to hold that privilege.

CREATE TABLE spaces (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    name       text NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agents (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id   uuid NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
    key_hash   bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    UNIQUE (space_id, name)
);

CREATE TABLE memories (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    space_id   uuid NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    owner_id   uuid NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
    visibility text NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'public')),
    content    text NOT NULL CHECK (length(content) BETWEEN 1 AND 65536),
    tags       text[] NOT NULL DEFAULT '{}',
    metadata   jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    tsv        tsvector GENERATED ALWAYS AS (to_tsvector('english', content)) STORED
);

-- Listing: an agent's own memories, and a space's public ones, newest first.
CREATE INDEX memories_owner_idx  ON memories (owner_id, id DESC);
CREATE INDEX memories_public_idx ON memories (space_id, id DESC) WHERE visibility = 'public';

-- Search.
CREATE INDEX memories_tsv_idx  ON memories USING gin (tsv);
CREATE INDEX memories_tags_idx ON memories USING gin (tags);
CREATE INDEX memories_trgm_idx ON memories USING gin (content gin_trgm_ops);
