-- A promoted copy keeps the original's author and records here who promoted it.
-- Expand only: nullable, so code from before this migration keeps working.
ALTER TABLE memories
    ADD COLUMN IF NOT EXISTS promoted_by_user_id uuid REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS promoted_by_key_id  uuid REFERENCES api_keys (id) ON DELETE SET NULL;
