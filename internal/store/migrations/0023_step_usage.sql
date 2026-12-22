-- A missing receipt is unknown, not a zero-cost run.
ALTER TABLE steps ADD COLUMN usage TEXT
    CHECK (usage IS NULL OR (run_id <> '' AND json_valid(usage) AND json_type(usage) = 'object'));
