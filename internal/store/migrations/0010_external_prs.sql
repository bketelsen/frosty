-- A pull request Frosty did not create is tracked through a task row marked
-- external, so the approval, merge wait and reconcile paths stay the same.
-- External tasks are never run, updated or sent back (ADR-0019).
ALTER TABLE tasks ADD COLUMN external INTEGER NOT NULL DEFAULT 0;
