-- A queued task can be moved to the front of the queue, for example a fix
-- for a red main (ADR-0023). Scheduling only: the approved plan is unchanged.
ALTER TABLE tasks ADD COLUMN priority INTEGER NOT NULL DEFAULT 0 CHECK(priority IN (0,1));
