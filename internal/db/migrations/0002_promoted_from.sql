-- A promoted copy names the memory it was copied from, while that one exists.
-- Expand only: nullable, so code from before this migration keeps working.
-- Give up rather than queue behind a long transaction, which would stall every query on memories.
SET LOCAL lock_timeout = '5s';

ALTER TABLE memories
    ADD COLUMN IF NOT EXISTS promoted_from uuid REFERENCES memories (id) ON DELETE SET NULL;

-- Deleting a memory looks up its copies through this.
CREATE INDEX IF NOT EXISTS memories_promoted_from_idx ON memories (promoted_from) WHERE promoted_from IS NOT NULL;
