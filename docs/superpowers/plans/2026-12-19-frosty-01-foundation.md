# Frosty slice 1: foundation — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `frosty serve` joins the tailnet, admits only Brian's untagged devices, keeps state in SQLite, and shows a Work page whose activity feed updates live over Datastar.

**Architecture:** One Go binary with explicit subcommands. `internal/store` owns SQLite and broadcasts a coalesced "something changed" signal; the web layer re-renders sections from the database on each signal and patches them into the page over one SSE stream. Identity comes from Tailscale `WhoIs` behind a small interface so tests use a fake.

**Tech Stack:** Go 1.27, `tailscale.com/tsnet` v1.106.7, `modernc.org/sqlite` v1.64.0 (with `modernc.org/libc` v1.80.1), `github.com/starfederation/datastar-go` v1.2.2 with the Datastar 1.0.5 client, `github.com/BurntSushi/toml` v1.6.0, `html/template`, `log/slog`.

**Spec:** `docs/superpowers/specs/2026-12-19-frosty-design.md` (§5, §7.1, §7.2, §8, §11, §14 invariants, §16). Roadmap: `docs/superpowers/plans/2026-12-19-frosty-roadmap.md` (package layout).

## Global Constraints

- Module path `github.com/bketelsen/frosty`; `go` directive `1.27.4` (tailscale.com v1.106.7 requires it).
- `CGO_ENABLED=0 go build ./cmd/frosty` must succeed. No cgo dependencies.
- Pin exactly: `tailscale.com v1.106.7`, `modernc.org/sqlite v1.64.0`, `modernc.org/libc v1.80.1`, `github.com/starfederation/datastar-go v1.2.2`, `github.com/BurntSushi/toml v1.6.0`.
- The Datastar client is vendored at `internal/web/static/datastar.js` (v1.0.5, from `https://cdn.jsdelivr.net/gh/starfederation/datastar@v1.0.5/bundles/datastar.js`) and served from the binary. No CDN at runtime, no other front-end framework.
- The repository is public: nothing homelab-specific (hostnames, tailnet names, IDs, IPs) and no secrets in committed files. The example config uses placeholders.
- Explicit subcommands; anything unknown or misconfigured fails loudly with a non-zero exit (spec §14).
- Secrets never appear in logs or error messages.
- All HTML goes through `html/template`; never convert stored or external text to `template.HTML`.
- Times are stored as UTC RFC 3339 with nanoseconds (`time.RFC3339Nano`).
- Tests must pass with `go test -race ./...`.

## Review Focus

1. A browser tab closed mid-stream: the SSE handler must return and unsubscribe; a leaked subscriber per closed tab is a memory leak on a long-running service. (Test in Task 5.)
2. `WhoIs` fails (peer not found, tsnet still starting): the request gets 403, never 500 or a panic, and the reason is logged without request bodies. (Test in Task 4.)
3. A config typo such as `max_task = 8`: rejected at startup naming the unknown key, not silently defaulted. (Test in Task 2.)
4. Restarting on an existing database: migrations already applied are skipped, and a gap or duplicate in migration numbers is a startup error. (Test in Task 3.)
5. `data_dir` missing or not writable: `serve` fails with a clear message before joining the tailnet, so a bad deploy never leaves a half-registered node. (Test in Task 6.)

---

### Task 1: Repository bootstrap, CLI dispatch, CI

**Files:**
- Create: `go.mod`, `cmd/frosty/main.go`, `cmd/frosty/main_test.go`, `.github/workflows/ci.yml`, `README.md`, `LICENSE` (MIT, copyright "Brian Ketelsen"), `.gitignore` (`/frosty`, `/dist/`, `*.db`, `*.db-*`)

**Interfaces:**
- Produces: `func run(ctx context.Context, args []string, stdout, stderr io.Writer) int` in package `main`; `var version = "dev"` (set with `-ldflags "-X main.version=..."`). Later tasks register subcommands in a `map[string]func(ctx context.Context, args []string, stdout, stderr io.Writer) error` named `commands`.

- [ ] **Step 1: Write the failing tests** in `cmd/frosty/main_test.go`:
  - `TestRunNoArgsPrintsUsage`: `run(ctx, nil, &out, &errb)` returns `2`; `errb` contains `usage: frosty <command>` and lists `serve` and `version`.
  - `TestRunUnknownCommandFails`: `run(ctx, []string{"bogus"}, ...)` returns `2`; `errb` contains `unknown command "bogus"`.
  - `TestRunVersion`: `run(ctx, []string{"version"}, ...)` returns `0`; `out` equals `"frosty dev\n"`.
- [ ] **Step 2: Run** `go test ./cmd/frosty/` — expect FAIL (no `run`).
- [ ] **Step 3: Implement** `main.go`: `main` wraps `run` with `signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)` and `os.Exit`. A command returning an error prints `frosty <cmd>: <err>` to stderr and exits `1`.
- [ ] **Step 4: Run** `go test ./cmd/frosty/` — expect PASS.
- [ ] **Step 5: Write CI** `.github/workflows/ci.yml`, on `pull_request` and `push` to `main`, `permissions: contents: read`, one job on `ubuntu-latest`: `actions/checkout@v4`; `actions/setup-go@v5` with `go-version-file: go.mod`; `test -z "$(gofmt -l .)"`; `go vet ./...`; `go test -race ./...`; `CGO_ENABLED=0 go build -o /dev/null ./cmd/frosty`; `go build -tags devmode -o /dev/null ./cmd/frosty`.
- [ ] **Step 6: Write `README.md`**: one paragraph on what Frosty is (from spec §1), the slice status, how to build (`CGO_ENABLED=0 go build ./cmd/frosty`), how to run locally with the dev build (Task 6), links to the spec and roadmap.
- [ ] **Step 7: Commit** `git commit -m "Bootstrap frosty: CLI dispatch, CI, README"`.

### Task 2: Configuration

**Files:**
- Create: `internal/config/config.go`, `internal/config/secret.go`, `internal/config/config_test.go`, `docs/frosty.example.toml`

**Interfaces:**
- Produces:
  ```go
  type Config struct {
      OwnerLogin string    `toml:"owner_login"`
      DataDir    string    `toml:"data_dir"`
      Tailnet    Tailnet   `toml:"tailnet"`
      MCP        MCP       `toml:"mcp"`
      Limits     Limits    `toml:"limits"`
      Webhook    Webhook   `toml:"webhook"`
      Apps       []App     `toml:"apps"`
      Stageflow  Stageflow `toml:"stageflow"`
  }
  type Tailnet struct{ Hostname, StateDir, AuthKeyFile string }            // toml: hostname, state_dir, auth_key_file
  type MCP struct{ AllowedNodes []string }                                  // allowed_nodes
  type Limits struct{ MaxTasks, MaxTasksPerRepo, Budget int; CITimeout Duration } // max_tasks, max_tasks_per_repo, budget, ci_timeout
  type Webhook struct{ Hostname, StateDir, AuthKeyFile, Socket string; AllowedNodes, AllowedTags []string } // hostname, state_dir, auth_key_file, socket, allowed_nodes, allowed_tags
  type App struct{ Name string; AppID int64; ClientID, PrivateKeyFile, ClientSecretFile, WebhookSecretFile string } // name, app_id, client_id, private_key_file, client_secret_file, webhook_secret_file
  type Stageflow struct{ MCPURL, TokenFile, ProjectRoot, StageAccount string } // mcp_url, token_file, project_root, stage_account
  type Duration struct{ time.Duration }  // UnmarshalText via time.ParseDuration

  func Load(path string) (*Config, error)   // parse, reject unknown keys, apply defaults, validate common rules
  func (c *Config) ValidateServe() error    // rules only `frosty serve` needs
  func (c *Config) DBPath() string          // filepath.Join(DataDir, "frosty.db")
  func ReadSecret(name string) (string, error)
  ```
  Slice 2 adds `ValidateWebhook`; slices 2–4 add fields to `App`, `Webhook`, `Stageflow` only if the spec needs them.

- [ ] **Step 1: Write the failing tests** in `config_test.go` (write TOML to `t.TempDir()`):
  - `TestLoadAppliesDefaults`: a file with only `owner_login = "brian@example"` and `data_dir = "/var/lib/frosty"` loads with `Tailnet.Hostname == "frosty"`, `Tailnet.StateDir == "/var/lib/frosty/tsnet"`, `Limits.MaxTasks == 4`, `Limits.MaxTasksPerRepo == 2`, `Limits.Budget == 4`, `Limits.CITimeout.Duration == 45*time.Minute`, `Webhook.Hostname == "frosty-hooks"`, `Webhook.Socket == "/run/frosty/events.sock"`.
  - `TestLoadRejectsUnknownKeys`: `[limits]\nmax_task = 8` fails; the error contains `limits.max_task`.
  - `TestLoadRejectsBadLimits`: `max_tasks = 0` fails; `max_tasks = 2` with `max_tasks_per_repo = 3` fails with an error containing `max_tasks_per_repo`.
  - `TestLoadRejectsDuplicateAppNames`: two `[[apps]]` named `frostyard` fail.
  - `TestValidateServe`: missing `owner_login` fails; relative `data_dir` fails; the minimal file above passes.
  - `TestReadSecretUsesCredentialsDirectory`: with `CREDENTIALS_DIRECTORY` set to a temp dir holding `webhook-frostyard` containing `"s3cret\n"`, `ReadSecret("webhook-frostyard")` returns `"s3cret"`. An absolute path is read as is. An empty file is an error. The error for a missing file names the path but never file contents.
  - `TestExampleConfigLoads`: `Load("../../docs/frosty.example.toml")` succeeds and `ValidateServe()` passes.
- [ ] **Step 2: Run** `go test ./internal/config/` — expect FAIL.
- [ ] **Step 3: Implement.** Use `toml.DecodeFile` and `MetaData.Undecoded()` for unknown keys. Owner login and node names compare case-insensitively later, so store them as given.
- [ ] **Step 4: Write `docs/frosty.example.toml`** with every key, placeholder values (`owner_login = "you@github"`, `allowed_nodes = ["your-workstation"]`, App IDs `0`), and a comment per section pointing to the spec section.
- [ ] **Step 5: Run** `go test ./internal/config/` — expect PASS.
- [ ] **Step 6: Commit** `git commit -m "Add TOML configuration with defaults and validation"`.

### Task 3: Store, migrations, events, settings, change notifications

**Files:**
- Create: `internal/events/broadcaster.go`, `internal/events/broadcaster_test.go`, `internal/store/store.go`, `internal/store/migrate.go`, `internal/store/migrations/0001_core.sql`, `internal/store/events.go`, `internal/store/settings.go`, `internal/store/store_test.go`

**Interfaces:**
- Produces:
  ```go
  // package events
  type Broadcaster struct{ /* mutex + set of cap-1 channels */ }
  func NewBroadcaster() *Broadcaster
  func (b *Broadcaster) Subscribe() (<-chan struct{}, func()) // cancel is idempotent
  func (b *Broadcaster) Notify()                              // non-blocking; coalesces
  func (b *Broadcaster) Len() int

  // package store
  type Store struct{ /* db *sql.DB; changes *events.Broadcaster */ }
  func Open(ctx context.Context, path string) (*Store, error)
  func (s *Store) Close() error
  func (s *Store) Changes() (<-chan struct{}, func())
  func (s *Store) ChangeSubscribers() int
  type Event struct{ ID int64; At time.Time; Kind, Subject, Summary string; Data json.RawMessage }
  func (s *Store) AppendEvent(ctx context.Context, e Event) (Event, error) // sets ID and At (UTC now), then notifies
  func (s *Store) RecentEvents(ctx context.Context, limit int) ([]Event, error) // newest first
  func (s *Store) Setting(ctx context.Context, key string) (string, bool, error)
  func (s *Store) SetSetting(ctx context.Context, key, value string) error // notifies
  ```
  Every write method in package `store`, in this slice and later ones, calls the unexported `s.notify()` after it commits. Later slices add their own `migrations/000N_<name>.sql` and query files in package `store`.

- [ ] **Step 1: Write the failing tests.**
  - `broadcaster_test.go`: `TestNotifyCoalesces` (two `Notify()` calls before a read leave exactly one pending signal); `TestCancelRemovesSubscriber` (`Len()` drops to 0; calling cancel twice is safe); `TestNotifyNeverBlocks` (100 `Notify()` calls with an unread subscriber return).
  - `store_test.go`: `TestOpenCreatesSchemaAndWAL` (`PRAGMA journal_mode` is `wal`, `PRAGMA foreign_keys` is `1`, table `events` exists); `TestOpenTwiceSkipsAppliedMigrations` (open, close, reopen the same file; `schema_migrations` still has one row for version 1); `TestMigrationsRejectGapsAndDuplicates` (call the unexported `checkMigrationOrder([]string{"0001_a.sql","0003_b.sql"})` and `{"0001_a.sql","0001_b.sql"}`; both error); `TestAppendEventNotifiesAndOrders` (subscribe, append two events, receive a signal, `RecentEvents(ctx, 10)` returns the second first with `At` in UTC); `TestSettingsRoundTrip` (missing key returns `ok == false`; set then get returns the value; overwriting replaces it).
- [ ] **Step 2: Run** `go test ./internal/events/ ./internal/store/` — expect FAIL.
- [ ] **Step 3: Implement.** Driver name `sqlite` (`modernc.org/sqlite`). DSN pragmas: `_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)`. `Open` creates the database file if needed but never its directory; a missing directory is a clear error. Migrations: `//go:embed migrations/*.sql`, sorted, version from the 4-digit prefix, each applied in its own transaction together with its `schema_migrations` row. The runner creates `schema_migrations(version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)` itself. `0001_core.sql` creates `events(id INTEGER PRIMARY KEY, at TEXT NOT NULL, kind TEXT NOT NULL, subject TEXT NOT NULL DEFAULT '', summary TEXT NOT NULL, data TEXT)` with an index on `at`, and `settings(key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`.
- [ ] **Step 4: Run** `go test -race ./internal/events/ ./internal/store/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add SQLite store with migrations, events, settings and change notifications"`.

### Task 4: Tailscale identity and access rules

**Files:**
- Create: `internal/tsauth/identity.go`, `internal/tsauth/local.go`, `internal/tsauth/middleware.go`, `internal/tsauth/tsauth_test.go`

**Interfaces:**
- Produces:
  ```go
  type Identity struct{ Login, Node string; Tags []string }
  func (i Identity) Tagged() bool
  type WhoIser interface{ WhoIs(ctx context.Context, remoteAddr string) (Identity, error) }
  type LocalClient struct{ C *local.Client } // tailscale.com/client/local; Login = UserProfile.LoginName, Node = Node.ComputedName, Tags = Node.Tags
  type Static struct{ ID Identity }          // fixed identity, for tests and the devmode build only
  func WithIdentity(ctx context.Context, id Identity) context.Context
  func FromContext(ctx context.Context) (Identity, bool)
  type Rule func(Identity) error
  func OwnerRule(owner string) Rule                 // untagged and login equal to owner (case-insensitive)
  func MCPRule(owner string, nodes []string) Rule   // OwnerRule and node in nodes (case-insensitive); used in slice 3
  func NodeRule(nodes, tags []string) Rule          // node in nodes or any tag in tags; tagged allowed; used in slice 2
  func Middleware(w WhoIser, rule Rule, log *slog.Logger) func(http.Handler) http.Handler
  ```
- [ ] **Step 1: Write the failing tests** (table-driven, fake `WhoIser`):
  - `TestOwnerRule`: owner untagged → allowed; owner login in different case → allowed; tagged node (Tags `["tag:server"]`, any login) → denied; other login → denied; empty login → denied.
  - `TestMCPRule`: owner on `"Workstation"` with nodes `["workstation"]` → allowed; owner on `"phone"` → denied; tagged → denied.
  - `TestNodeRule`: node `"caddy"` in nodes → allowed; tags `["tag:caddy"]` in tags → allowed; neither → denied; empty lists → always denied.
  - `TestMiddlewareForbidsOnWhoIsError`: the fake returns an error; response is `403`, body `forbidden\n`, the next handler is not called, nothing panics.
  - `TestMiddlewarePutsIdentityInContext`: allowed request; the next handler reads `FromContext` and sees the identity.
- [ ] **Step 2: Run** `go test ./internal/tsauth/` — expect FAIL.
- [ ] **Step 3: Implement.** A nil `Node` or `UserProfile` in the WhoIs response is an error. Log denials at `Info` with remote address, node, login and the rule's reason; never log headers or bodies.
- [ ] **Step 4: Run** `go test -race ./internal/tsauth/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add Tailscale identity and access rules"`.

### Task 5: Dashboard shell and live Work page

**Files:**
- Create: `internal/web/server.go`, `internal/web/work.go`, `internal/web/templates/layout.html`, `internal/web/templates/work.html`, `internal/web/static/app.css`, `internal/web/static/datastar.js`, `internal/web/web_test.go`

**Interfaces:**
- Consumes: `store.Store` (`RecentEvents`, `Changes`, `ChangeSubscribers`), `tsauth.FromContext`.
- Produces: `func New(st *store.Store, log *slog.Logger) (*Server, error)`; `func (s *Server) Handler() http.Handler`. The handler expects an identity in the request context (the caller wraps it with `tsauth.Middleware`) and returns `403` if there is none, as a second line of defence. Routes: `GET /` (Work), `GET /live/work` (SSE), `GET /static/` (embedded assets). Later slices add routes in their own files in this package.

- [ ] **Step 1: Write the failing tests** with `httptest`, wrapping `Handler()` in a test middleware that injects `tsauth.Identity{Login: "brian@example", Node: "workstation"}`:
  - `TestWorkPageRenders`: `GET /` is `200`, `text/html`; body contains `Frosty`, `brian@example · workstation`, `data-init="@get('/live/work')"`, sections with ids `needs-you`, `running`, `queued`, `activity`, and the empty-state text `Nothing needs you.`
  - `TestHandlerRequiresIdentity`: without the injecting middleware, `GET /` is `403`.
  - `TestWorkPageEscapesEventText`: an event with summary `<script>alert(1)</script>` renders escaped (`&lt;script&gt;`).
  - `TestLiveWorkStreamsPatches`: open `GET /live/work` with a cancellable context; the first SSE data contains `datastar-patch-elements` and `id="activity"`; `AppendEvent` with summary `Watch added for example/repo`; within 2 seconds the stream contains that summary.
  - `TestLiveWorkUnsubscribesOnDisconnect`: after cancelling the request context, `ChangeSubscribers()` returns `0` within 2 seconds.
  - `TestStaticAssets`: `GET /static/datastar.js` is `200` and starts with `// Datastar v1.0.5`; `GET /static/app.css` is `200` with `text/css`.
- [ ] **Step 2: Run** `go test ./internal/web/` — expect FAIL.
- [ ] **Step 3: Implement.** Templates and static files embedded with `//go:embed`. Port the look from `docs/mockups/dashboard-v2.html` (its `<style>` block into `app.css`; header, nav and section structure into the templates). Nav shows Work, Pull requests, Memory; only Work is a link in this slice. The header shows a live indicator (`id="live"`) and `login · node`. Activity shows the 50 most recent events (time as `15:04` local, summary, kind). The SSE handler (`datastar.NewSSE`) patches `#live` to its connected state and `#activity` on connect, then re-renders `#activity` from the database on every change signal until the request context ends; it always calls the cancel function from `Changes()`.
- [ ] **Step 4: Run** `go test -race ./internal/web/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add dashboard shell with a live Work page"`.

### Task 6: `frosty serve`

**Files:**
- Create: `cmd/frosty/serve.go`, `cmd/frosty/serve_devmode.go` (`//go:build devmode`), `cmd/frosty/serve_nodev.go` (`//go:build !devmode`), `cmd/frosty/serve_test.go`, `cmd/frosty/serve_devmode_test.go` (`//go:build devmode`)
- Modify: `cmd/frosty/main.go` (register `serve`), `README.md` (dev run instructions)

**Interfaces:**
- Consumes: everything above.
- Produces: `func newRootHandler(web http.Handler, who tsauth.WhoIser, cfg *config.Config, log *slog.Logger) http.Handler` — every path goes through `tsauth.Middleware(who, tsauth.OwnerRule(cfg.OwnerLogin), log)` to `web`. Slice 3 adds `/mcp` here with `MCPRule`.

- [ ] **Step 1: Write the failing tests** in `serve_test.go`:
  - `TestRootHandlerAdmitsOnlyOwner`: with a fake `WhoIser` keyed by remote address, the owner gets `200` on `/`; a tagged node gets `403`; another login gets `403`.
  - `TestServeFailsWithoutConfig`: `run(ctx, []string{"serve", "-config", "/nonexistent.toml"}, ...)` returns `1` and stderr names the path.
  - `TestServeFailsOnMissingDataDir`: a valid config whose `data_dir` does not exist returns `1` with `data_dir` in the message, and no tsnet state directory is created.
  - In `serve_devmode_test.go`: `TestDevListenRejectsNonLoopback`: `serve -config <valid> -dev-listen 0.0.0.0:8080` returns `1` with `loopback` in the message.
- [ ] **Step 2: Run** `go test ./cmd/frosty/ && go test -tags devmode ./cmd/frosty/` — expect FAIL.
- [ ] **Step 3: Implement `serve`.** Flags: `-config` (default `/etc/frosty/frosty.toml`). Order: load and `ValidateServe`; check `data_dir` exists and is writable; `store.Open(cfg.DBPath())`; append event `service.started` with summary `Frosty started (version <v>)`; start `tsnet.Server{Hostname: cfg.Tailnet.Hostname, Dir: cfg.Tailnet.StateDir}` (auth key from `ReadSecret(cfg.Tailnet.AuthKeyFile)` when set, else tsnet's own `TS_AUTHKEY`), `ListenTLS("tcp", ":443")`, `LocalClient()`; serve `newRootHandler` with `http.Server{ReadHeaderTimeout: 10 * time.Second}`; on context cancel, `Shutdown` with a 10-second timeout, then close tsnet and the store. tsnet's own logs go to the logger at `Debug`.
- [ ] **Step 4: Implement devmode.** Only in builds with `-tags devmode`: flag `-dev-listen <addr>` skips tsnet, refuses any host that is not `127.0.0.1`, `::1` or `localhost`, uses `tsauth.Static{ID: Identity{Login: cfg.OwnerLogin, Node: "devmode"}}`, and logs a warning at startup. Release builds have no such flag (`serve_nodev.go` adds nothing).
- [ ] **Step 5: Run** `go test -race ./... && go test -tags devmode ./cmd/frosty/` — expect PASS. Then `CGO_ENABLED=0 go build -o /tmp/frosty ./cmd/frosty` succeeds.
- [ ] **Step 6: Manual check.** `go build -tags devmode -o /tmp/frosty-dev ./cmd/frosty`, run it with a temp config and `-dev-listen 127.0.0.1:8099`; `curl -s localhost:8099/` contains `Nothing needs you.`; `curl -sN localhost:8099/live/work` prints a `datastar-patch-elements` event containing `Frosty started`.
- [ ] **Step 7: Commit** `git commit -m "Add frosty serve on tsnet with a devmode loopback listener"`.
