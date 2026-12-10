ALTER TABLE operations ADD COLUMN params jsonb NOT NULL DEFAULT '{}';
ALTER TABLE clusters ADD COLUMN refs_hash text NOT NULL DEFAULT '';
ALTER TABLE clusters ADD COLUMN refs_checked_at timestamptz;
ALTER TABLE clusters ADD COLUMN last_error text NOT NULL DEFAULT '';
