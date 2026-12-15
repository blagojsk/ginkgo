-- Sign-in with Google or GitHub, OAuth for MCP clients and browser sessions in
-- the database (docs/design/sign-in.md). Expand only: existing keys keep working.

ALTER TABLE users ADD COLUMN operator boolean NOT NULL DEFAULT false;

CREATE TABLE user_identities (
    id         uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    provider   text NOT NULL CHECK (provider IN ('google', 'github')),
    hint       text NOT NULL CHECK (hint = lower(hint) AND length(hint) BETWEEN 1 AND 320),
    subject    text CHECK (length(subject) BETWEEN 1 AND 255),
    created_at timestamptz NOT NULL DEFAULT now(),
    bound_at   timestamptz,
    UNIQUE (user_id, provider),
    UNIQUE (provider, hint),
    UNIQUE (provider, subject)
);

CREATE TABLE oauth_clients (
    id            uuid PRIMARY KEY DEFAULT uuidv7(),
    name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 128),
    redirect_uris text[] NOT NULL CHECK (cardinality(redirect_uris) BETWEEN 1 AND 8),
    created_at    timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE api_keys
    ADD COLUMN kind text NOT NULL DEFAULT 'key' CHECK (kind IN ('key', 'oauth', 'web')),
    ADD COLUMN client_id uuid REFERENCES oauth_clients (id) ON DELETE CASCADE,
    ALTER COLUMN key_hash DROP NOT NULL,
    ADD CHECK ((kind = 'key') = (key_hash IS NOT NULL)),
    ADD CHECK ((kind = 'oauth') = (client_id IS NOT NULL)),
    ADD CHECK (kind = 'key' OR user_id IS NOT NULL);

CREATE INDEX ON api_keys (user_id, client_id) WHERE kind = 'oauth' AND revoked_at IS NULL;

CREATE TABLE oauth_tokens (
    token_hash bytea PRIMARY KEY,
    key_id     uuid NOT NULL REFERENCES api_keys (id) ON DELETE CASCADE,
    kind       text NOT NULL CHECK (kind IN ('access', 'refresh', 'session')),
    expires_at timestamptz NOT NULL,
    used_at    timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX ON oauth_tokens (key_id);
CREATE INDEX ON oauth_tokens (expires_at);

CREATE TABLE oauth_codes (
    code_hash      bytea PRIMARY KEY,
    client_id      uuid NOT NULL REFERENCES oauth_clients (id) ON DELETE CASCADE,
    user_id        uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    redirect_uri   text NOT NULL,
    code_challenge text NOT NULL,
    expires_at     timestamptz NOT NULL
);

CREATE TABLE sign_ins (
    state_hash   bytea PRIMARY KEY,
    browser_hash bytea NOT NULL,
    provider     text NOT NULL,
    verifier     text NOT NULL,
    nonce        text NOT NULL,
    purpose      text NOT NULL CHECK (purpose IN ('app', 'admin', 'oauth', 'consent')),
    request      jsonb,
    expires_at   timestamptz NOT NULL
);
