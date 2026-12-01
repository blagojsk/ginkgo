-- Layered memory model; see docs/design/memory-model.md.
-- Extensions (pg_trgm, vector) are created by deploy/provision.sh as the
-- postgres superuser; the app role is not expected to hold that privilege.

CREATE TABLE orgs (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    slug       text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name       text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    handle     text NOT NULL UNIQUE CHECK (handle ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name       text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE org_members (
    org_id     uuid NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role       text NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'admin', 'member')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, user_id)
);
CREATE INDEX org_members_user_idx ON org_members (user_id);

-- A workspace is owned by an org (a shared, members-only container) or by a
-- user (personal), never both.
CREATE TABLE workspaces (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id        uuid REFERENCES orgs (id) ON DELETE CASCADE,
    owner_user_id uuid REFERENCES users (id) ON DELETE CASCADE,
    slug          text NOT NULL CHECK (slug ~ '^[a-z0-9][a-z0-9._-]{0,99}$'),
    name          text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    CHECK ((org_id IS NULL) <> (owner_user_id IS NULL))
);
CREATE UNIQUE INDEX workspaces_org_slug  ON workspaces (org_id, slug) WHERE org_id IS NOT NULL;
CREATE UNIQUE INDEX workspaces_user_slug ON workspaces (owner_user_id, slug) WHERE owner_user_id IS NOT NULL;

CREATE TABLE workspace_members (
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role         text NOT NULL DEFAULT 'writer' CHECK (role IN ('writer', 'reader')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, user_id)
);
CREATE INDEX workspace_members_user_idx ON workspace_members (user_id);

-- Every memory lives in exactly one scope. Shapes per kind:
--   org            org_id
--   user           user_id
--   workspace      org_id + workspace_id      (org workspaces only)
--   user_workspace user_id + workspace_id     (org or personal workspace)
CREATE TABLE scopes (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    kind         text NOT NULL CHECK (kind IN ('org', 'user', 'workspace', 'user_workspace')),
    org_id       uuid REFERENCES orgs (id) ON DELETE CASCADE,
    workspace_id uuid REFERENCES workspaces (id) ON DELETE CASCADE,
    user_id      uuid REFERENCES users (id) ON DELETE CASCADE,
    UNIQUE NULLS NOT DISTINCT (kind, org_id, workspace_id, user_id),
    CHECK (CASE kind
        WHEN 'org'            THEN org_id IS NOT NULL AND workspace_id IS NULL AND user_id IS NULL
        WHEN 'user'           THEN user_id IS NOT NULL AND org_id IS NULL AND workspace_id IS NULL
        WHEN 'workspace'      THEN org_id IS NOT NULL AND workspace_id IS NOT NULL AND user_id IS NULL
        WHEN 'user_workspace' THEN user_id IS NOT NULL AND workspace_id IS NOT NULL AND org_id IS NULL
    END)
);

-- An API key acts as a user, or as an org (optionally pinned to one of its
-- workspaces).
CREATE TABLE api_keys (
    id           uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id      uuid REFERENCES users (id) ON DELETE CASCADE,
    org_id       uuid REFERENCES orgs (id) ON DELETE CASCADE,
    workspace_id uuid REFERENCES workspaces (id) ON DELETE CASCADE,
    name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
    key_hash     bytea NOT NULL UNIQUE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    revoked_at   timestamptz,
    CHECK ((user_id IS NULL) <> (org_id IS NULL)),
    CHECK (workspace_id IS NULL OR org_id IS NOT NULL)
);

CREATE TABLE memories (
    id             uuid PRIMARY KEY DEFAULT uuidv7(),
    scope_id       uuid NOT NULL REFERENCES scopes (id) ON DELETE CASCADE,
    author_user_id uuid REFERENCES users (id) ON DELETE SET NULL,
    author_key_id  uuid REFERENCES api_keys (id) ON DELETE SET NULL,
    key            text CHECK (length(key) BETWEEN 1 AND 128),
    content        text NOT NULL CHECK (length(content) BETWEEN 1 AND 65536),
    tags           text[] NOT NULL DEFAULT '{}',
    metadata       jsonb NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    tsv            tsvector GENERATED ALWAYS AS (to_tsvector('english', content)) STORED
);

CREATE INDEX memories_scope_idx ON memories (scope_id, id DESC);
-- One memory per key per scope; the same key in a more specific scope overrides.
CREATE UNIQUE INDEX memories_scope_key ON memories (scope_id, key) WHERE key IS NOT NULL;
CREATE INDEX memories_key_idx  ON memories (key) WHERE key IS NOT NULL;
CREATE INDEX memories_tsv_idx  ON memories USING gin (tsv);
CREATE INDEX memories_tags_idx ON memories USING gin (tags);
CREATE INDEX memories_trgm_idx ON memories USING gin (content gin_trgm_ops);
