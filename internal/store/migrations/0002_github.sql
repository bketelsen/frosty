CREATE TABLE github_user_tokens (
 app TEXT PRIMARY KEY,
 login TEXT NOT NULL,
 refresh_token TEXT NOT NULL,
 refresh_expires_at TEXT NOT NULL,
 updated_at TEXT NOT NULL
);

CREATE TABLE github_installation_repos (
 full_name TEXT PRIMARY KEY,
 app TEXT NOT NULL,
 installation_id INTEGER NOT NULL,
 account TEXT NOT NULL,
 default_branch TEXT NOT NULL,
 private INTEGER NOT NULL,
 updated_at TEXT NOT NULL
);

CREATE TABLE webhook_deliveries (
 delivery_id TEXT PRIMARY KEY,
 received_at TEXT NOT NULL,
 event TEXT NOT NULL,
 repo TEXT NOT NULL
);
