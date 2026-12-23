-- When automatic vetting last tried and failed to revalidate a head live. It
-- lets later passes reach other candidates when earlier ones keep failing. It
-- is not the once-only ledger and never blocks a retry on a later pass.
CREATE TABLE dependabot_vet_attempts (
    repo TEXT NOT NULL,
    number INTEGER NOT NULL,
    head_sha TEXT NOT NULL,
    attempted_at TEXT NOT NULL,
    PRIMARY KEY (repo, number, head_sha)
);
