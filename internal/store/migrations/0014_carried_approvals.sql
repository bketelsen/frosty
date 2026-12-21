-- An owner's merge approval canceled only because the base moved carries to
-- a clean same-patch replay of that head (ADR-0024). merge_waits.approval_id
-- stays the original passkey approval, including for a wait made from a carry.
CREATE TABLE carried_approvals (
  task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
  approval_id INTEGER NOT NULL REFERENCES approvals(id),
  head TEXT NOT NULL,            -- the head the approval covered
  method TEXT NOT NULL,          -- the merge method chosen at approval time
  replay_commit TEXT NOT NULL DEFAULT '',  -- set when a qualifying replay starts
  approved_at TEXT NOT NULL,     -- the original passkey approval's approvals.at
  created_at TEXT NOT NULL
);
