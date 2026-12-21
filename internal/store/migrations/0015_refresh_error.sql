-- The last finished PR refresh failure, shown on the task page. Empty when the last refresh succeeded.
ALTER TABLE tasks ADD COLUMN refresh_error TEXT NOT NULL DEFAULT '';
