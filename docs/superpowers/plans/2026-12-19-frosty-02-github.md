# Frosty slice 2: GitHub Apps and webhooks — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Frosty can act as each of its two private GitHub Apps with short-lived narrowed tokens, link Brian's GitHub account to each App, receive signed webhooks through a separate tailnet-only process, keep Caddy's GitHub IP allowlist current, and create the Apps through GitHub's manifest flow.

**Architecture:** `internal/github` holds App auth, token minting and caching, a small REST/GraphQL client, and the user-token OAuth flow; it uses `store` only for row types and reaches it through two small interfaces (`UserTokenStore`, `InstallStore`), so tests use fakes. `internal/webhook` holds the receiver (run by `frosty webhook` on its own tsnet node) and the serve-side Unix-socket listener. `internal/caddyips` and `frosty app-setup` are standalone commands.

**Tech Stack:** Go stdlib (`crypto/rsa`, `crypto/hmac`, `net/http`, `net`), `github.com/golang-jwt/jwt/v5` for the App JWT, slice 1's packages.

**Spec:** `docs/superpowers/specs/2026-12-19-frosty-design.md` §7.1, §7.2, §7.4, §16, §18. Builds on slice 1's interfaces (see `docs/superpowers/plans/2026-12-19-frosty-01-foundation.md`).

## Global Constraints

- Everything in slice 1's Global Constraints.
- Tokens (installation, user access, refresh, JWT) and secrets never appear in logs, errors, events, or `fmt` output. `github.Token` and `github.UserToken` implement `String()`/`GoString()` as `[redacted]`.
- App permissions are exactly: `contents: write`, `pull_requests: write`, `checks: write`, `actions: write`, `issues: read`, `statuses: read`, `metadata: read`. **No `workflows` permission anywhere.**
- App events are exactly: `pull_request`, `pull_request_review`, `check_run`, `check_suite`, `status`, `workflow_run`, `push`, `issues` (`installation` and `installation_repositories` are always delivered).
- Webhook body cap: 25 MiB (`25 << 20`). Signature check (`X-Hub-Signature-256`, HMAC-SHA256 over the raw body, `hmac.Equal`) happens before any parsing.
- Repository names are normalized to lowercase `owner/name` everywhere.
- HTTP clients set `User-Agent: frosty/<version>`, a 20-second timeout, and `Accept: application/vnd.github+json`, `X-GitHub-Api-Version: 2022-11-28`.
- Migration number for this slice is `0002`. Slice 3 uses `0003` and merges after this slice.

## Review Focus

1. A webhook for an App id that is not configured, or with no signature header: rejected with 401 before the body is parsed, and nothing reaches serve. (Test in Task 4.)
2. `frosty serve` is down or restarting when a webhook arrives: the receiver answers 502 quickly and logs the delivery id, so the delivery can be redelivered from GitHub's UI; it never blocks GitHub's 10-second timeout. (Test in Task 4.)
3. A refresh token is rotated by GitHub on every refresh: the new one must be saved before the access token is used, or a crash loses the link. (Test in Task 2.)
4. GitHub's `/meta` returns an empty or malformed `hooks` list: `caddy-ips` keeps the existing snippet, does not reload Caddy, and exits non-zero. (Test in Task 5.)
5. A token that is close to expiry (under 5 minutes left) is never handed out; a new one is minted. (Test in Task 1.)

---

### Task 1: App auth, narrowed installation tokens, REST and GraphQL client

**Files:**
- Modify: `internal/config/config.go`, `internal/config/config_test.go`, `docs/frosty.example.toml`
- Create: `internal/github/app.go`, `internal/github/client.go`, `internal/github/tokens.go`, `internal/github/errors.go`, `internal/github/github_test.go`, `internal/github/fake_test.go` (an `httptest` fake GitHub reused by later tests in the package)

**Interfaces:**
- Consumes: `config.App`, `config.ReadSecret`.
- Produces:
  ```go
  // config additions
  type GitHub struct{ UserLogin, APIURL, WebURL string } // toml: user_login, api_url (default "https://api.github.com"), web_url (default "https://github.com")
  // Config gains: GitHub GitHub `toml:"github"`; App gains: Account string `toml:"account"` (the org or user that owns the App)
  func (c *Config) ValidateWebhook() error // at least one app with app_id and webhook_secret_file; webhook.socket absolute; allowed_nodes or allowed_tags non-empty

  // package github
  type Permissions map[string]string
  var ReadPermissions = Permissions{"contents": "read", "issues": "read", "pull_requests": "read", "actions": "read", "checks": "read", "statuses": "read", "metadata": "read"}
  type App struct{ Name, Account, ClientID string; AppID int64 /* + unexported key, clientSecret */ }
  func LoadApps(apps []config.App) ([]*App, error)          // reads private keys and client secrets via config.ReadSecret
  func NewApp(name, account, clientID string, appID int64, key *rsa.PrivateKey, clientSecret string) *App // for tests
  type Options struct{ APIURL, WebURL, UserAgent string; HTTP *http.Client; Now func() time.Time }
  type Client struct{ /* apps, options, token cache, repo→installation cache */ }
  func NewClient(apps []*App, opts Options) *Client
  func (c *Client) Apps() []*App
  func (c *Client) AppJWT(app *App) (string, error)        // RS256; iss = ClientID if set else AppID; iat = now-60s; exp = now+9m
  func (c *Client) InstallationForRepo(ctx context.Context, repo string) (*App, int64, error) // GET /repos/{repo}/installation with each App's JWT; ErrNotInstalled if none; cached 10 minutes
  func (c *Client) RepoToken(ctx context.Context, repo string, perms Permissions) (Token, error) // narrowed to that repository and perms; cached until 5 minutes before expiry
  func (c *Client) InstallationToken(ctx context.Context, app *App, installationID int64, repos []string, perms Permissions) (Token, error)
  type Token struct{ Value string; ExpiresAt time.Time }    // String() and GoString() return "[redacted]"
  func (c *Client) REST(ctx context.Context, token, method, path string, body, out any) (http.Header, error) // path relative to APIURL; nil out discards
  func (c *Client) GraphQL(ctx context.Context, token, query string, vars map[string]any, out any) error // errors[] in the response become an error
  type APIError struct{ Status int; Message, DocumentationURL string } // Error() includes status and message
  var ErrNotInstalled = errors.New("github: app not installed on repository")
  ```
- [ ] **Step 1: Write the failing tests:**
  - `TestLoadConfigGitHubDefaults` (config): defaults `https://api.github.com`, `https://github.com`; `TestValidateWebhook` covers each rule.
  - `TestAppJWT`: parse with the test key's public half; `alg` RS256; `iss` equals the client id; `iat` is now−60s and `exp` now+9m using a fixed `Now`.
  - `TestRepoTokenNarrowsRequest`: the fake receives `POST /app/installations/42/access_tokens` with `Authorization: Bearer <jwt>` and JSON body exactly `{"repositories":["frosty"],"permissions":{"contents":"read"}}`; a second call returns the cached token with no new request.
  - `TestRepoTokenRenewsNearExpiry`: the fake issues a token expiring in 4 minutes; the next call mints again.
  - `TestInstallationForRepoTriesEachApp`: app A gets 404, app B gets `{"id": 7}`; returns B and 7. Both 404 → `errors.Is(err, ErrNotInstalled)`.
  - `TestTokenNeverPrints`: `fmt.Sprintf("%v %+v %#v", tok, tok, tok)` does not contain the token value.
  - `TestRESTParsesAPIError`: a 422 with `{"message":"Validation Failed"}` returns `*APIError` with status 422.
  - `TestGraphQLErrors`: a 200 with `{"errors":[{"message":"x"}]}` returns an error containing `x`.
- [ ] **Step 2: Run** `go test ./internal/config/ ./internal/github/` — expect FAIL.
- [ ] **Step 3: Implement.** Add `github.com/golang-jwt/jwt/v5` (latest v5). Keys are PKCS#1 or PKCS#8 PEM. Repository parameter for narrowing is the repository *name* without owner, as GitHub requires.
- [ ] **Step 4: Run** `go test -race ./internal/config/ ./internal/github/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add GitHub App auth with narrowed installation tokens"`.

### Task 2: Brian's user tokens

**Files:**
- Create: `internal/store/migrations/0002_github.sql`, `internal/store/github.go`, `internal/store/github_test.go`, `internal/github/user.go`, `internal/github/user_test.go`

**Interfaces:**
- Produces:
  ```go
  // package store
  type GitHubUserToken struct{ App, Login, Refresh string; RefreshExpiresAt, UpdatedAt time.Time }
  func (s *Store) SaveGitHubUserToken(ctx context.Context, t GitHubUserToken) error
  func (s *Store) GitHubUserToken(ctx context.Context, app string) (GitHubUserToken, bool, error)
  type InstallationRepo struct{ FullName, App string; InstallationID int64; Account, DefaultBranch string; Private bool }
  func (s *Store) ReplaceInstallationRepos(ctx context.Context, app string, installationID int64, account string, repos []InstallationRepo) error // one transaction; removes repos no longer listed for that installation
  func (s *Store) InstallationRepos(ctx context.Context) ([]InstallationRepo, error)
  func (s *Store) RecordDelivery(ctx context.Context, id, event, repo string) (fresh bool, err error) // false if already seen
  func (s *Store) PruneDeliveries(ctx context.Context, olderThan time.Time) error

  // package github
  type UserToken struct{ Access string; AccessExpiresAt time.Time; Refresh string; RefreshExpiresAt time.Time } // String()/GoString() redact
  func (c *Client) UserAuthorizeURL(app *App, state, redirectURI string) string
  func (c *Client) ExchangeUserCode(ctx context.Context, app *App, code, redirectURI string) (UserToken, error)
  func (c *Client) RefreshUserToken(ctx context.Context, app *App, refresh string) (UserToken, error)
  func (c *Client) UserLogin(ctx context.Context, access string) (string, error) // GET /user
  type UserTokenStore interface {
      SaveGitHubUserToken(ctx context.Context, t store.GitHubUserToken) error
      GitHubUserToken(ctx context.Context, app string) (store.GitHubUserToken, bool, error)
  }
  type UserTokens struct{ /* client, store, expected login, in-memory access cache */ }
  func NewUserTokens(c *Client, st UserTokenStore, expectedLogin string) *UserTokens
  func (u *UserTokens) Link(ctx context.Context, app *App, code, redirectURI string) (login string, err error) // exchange, check login equals expectedLogin (case-insensitive), save
  func (u *UserTokens) Access(ctx context.Context, app *App) (string, error) // cached if >5 min left, else refresh, save rotated refresh token, then return
  var ErrUserNotLinked = errors.New("github: user account not linked for this app")
  ```
  `0002_github.sql` creates `github_user_tokens(app TEXT PRIMARY KEY, login TEXT NOT NULL, refresh_token TEXT NOT NULL, refresh_expires_at TEXT NOT NULL, updated_at TEXT NOT NULL)`, `github_installation_repos(full_name TEXT PRIMARY KEY, app TEXT NOT NULL, installation_id INTEGER NOT NULL, account TEXT NOT NULL, default_branch TEXT NOT NULL, private INTEGER NOT NULL, updated_at TEXT NOT NULL)`, `webhook_deliveries(delivery_id TEXT PRIMARY KEY, received_at TEXT NOT NULL, event TEXT NOT NULL, repo TEXT NOT NULL)`.
- [ ] **Step 1: Write the failing tests:**
  - store: `TestGitHubUserTokenRoundTrip`; `TestReplaceInstallationReposRemovesStale`; `TestRecordDeliveryDedupes` (first call fresh, second not); `TestPruneDeliveries`.
  - github: `TestUserAuthorizeURL` (contains `client_id`, `state`, `redirect_uri`, host from `WebURL`); `TestExchangeUserCode` (fake `POST /login/oauth/access_token` on `WebURL` receives `client_id`, `client_secret`, `code`, `redirect_uri`; returns `access_token`, `expires_in: 28800`, `refresh_token`, `refresh_token_expires_in: 15897600`); `TestLinkRejectsOtherLogin` (`/user` returns `someone-else`; nothing saved); `TestAccessRefreshesAndSavesRotatedTokenFirst` (expired access; fake returns a new refresh token; the store holds the new refresh token before `Access` returns, and a store whose `Save` fails makes `Access` return an error without the access token); `TestAccessNotLinked` (`errors.Is(err, ErrUserNotLinked)`).
- [ ] **Step 2: Run** `go test ./internal/store/ ./internal/github/` — expect FAIL.
- [ ] **Step 3: Implement.** The OAuth token endpoint is form-encoded and answers JSON when sent `Accept: application/json`; an `error` field in a 200 response is an error.
- [ ] **Step 4: Run** `go test -race ./internal/store/ ./internal/github/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add GitHub user-token linking with rotation-safe refresh"`.

### Task 3: Installation sync and the GitHub settings page

**Files:**
- Create: `internal/github/sync.go`, `internal/github/sync_test.go`, `internal/web/github.go`, `internal/web/templates/settings_github.html`, `internal/web/github_test.go`
- Modify: `internal/web/server.go` (optional GitHub dependencies), `internal/web/templates/layout.html` (Settings link in the header)

**Interfaces:**
- Produces:
  ```go
  // package github
  type InstallStore interface{ ReplaceInstallationRepos(ctx context.Context, app string, installationID int64, account string, repos []store.InstallationRepo) error }
  func (c *Client) SyncInstallations(ctx context.Context, st InstallStore) error // per App: GET /app/installations (JWT); per installation: token with {"metadata":"read"}, GET /installation/repositories (all pages)

  // package web
  type GitHubDeps struct{ Client *github.Client; Users *github.UserTokens; Store *store.Store; BaseURL string } // BaseURL e.g. "https://frosty.<tailnet>.ts.net"
  func (s *Server) WithGitHub(d GitHubDeps) // registers the routes below
  ```
  Routes: `GET /settings/github` (each App: account, installed repositories, link status with login and refresh-token expiry, a Link button); `GET /github/link/{app}` (302 to `UserAuthorizeURL` with a single-use random 32-byte state bound to the app, valid 10 minutes, redirect URI `BaseURL + "/github/callback"`); `GET /github/callback` (checks state, `Link`, then 303 to `/settings/github`; failure shows the reason without token text).
- [ ] **Step 1: Write the failing tests:** `TestSyncInstallationsPagesAndReplaces` (two pages via `Link` header; store receives all repos lowercased); `TestSettingsPageListsApps`; `TestLinkRedirectCarriesState`; `TestCallbackRejectsUnknownOrReusedState` (400; nothing linked); `TestCallbackLinksAndRedirects`.
- [ ] **Step 2: Run** — expect FAIL. **Step 3: Implement.** **Step 4: Run** `go test -race ./internal/github/ ./internal/web/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Sync App installations and link Brian's account from settings"`.

### Task 4: Webhook receiver, socket listener, `frosty webhook`, serve wiring

**Files:**
- Create: `internal/webhook/signature.go`, `internal/webhook/notice.go`, `internal/webhook/receiver.go`, `internal/webhook/listener.go`, `internal/webhook/webhook_test.go`, `cmd/frosty/webhook.go`
- Modify: `cmd/frosty/main.go` (register `webhook`), `cmd/frosty/serve.go` (load Apps, start the listener and an hourly installation sync when Apps are configured; pass `GitHubDeps` with `BaseURL` from `tsnet.Server.CertDomains()[0]`)

**Interfaces:**
- Produces:
  ```go
  func VerifySignature(secret []byte, body []byte, header string) error // header "sha256=<hex>"
  type Notice struct {
      AppID int64 `json:"app_id"`; Event string `json:"event"`; Action string `json:"action,omitempty"`
      DeliveryID string `json:"delivery_id"`; InstallationID int64 `json:"installation_id,omitempty"`
      Repo string `json:"repo,omitempty"`; Number int `json:"number,omitempty"`; Ref string `json:"ref,omitempty"`; HeadSHA string `json:"head_sha,omitempty"`
  }
  func ParseNotice(appID int64, event, deliveryID string, body []byte) (Notice, error)
  func (n Notice) Validate() error // event in the allowlist (§7.4 events plus installation, installation_repositories, ping); repo empty or matches ^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]{1,100}$; delivery id 1–64 chars of [A-Za-z0-9-]
  type Receiver struct{ Secrets map[int64][]byte; Socket string; MaxBody int64; Log *slog.Logger } // http.Handler for POST /github/webhook
  type NoticeHandler interface{ HandleNotice(ctx context.Context, n Notice) }
  type Listener struct{ Path string; Store *store.Store; Handler NoticeHandler; Log *slog.Logger }
  func (l *Listener) Serve(ctx context.Context) error // removes a stale socket, listens, chmod 0660, one JSON line per connection, max 4096 bytes
  ```
  Receiver order: method must be POST (405); app id from `X-GitHub-Hook-Installation-Target-ID` must be configured (401); body read with `http.MaxBytesReader` (413 over the cap); `VerifySignature` (401); `ParseNotice` and `Validate` (400); forward one JSON line to `Socket` with a 3-second deadline (502 on failure); 202. `ping` events answer 202 without forwarding.
  The listener validates again, calls `RecordDelivery` (duplicates are dropped), appends event kind `github.<event>` with a summary such as `pull_request synchronize on owner/repo#12`, then calls `Handler`. The serve-side handler in this slice re-runs `SyncInstallations` for `installation` and `installation_repositories` events and does nothing else; later slices extend it.
  `frosty webhook -config <path>`: `ValidateWebhook`; read each App's webhook secret; start tsnet node `cfg.Webhook.Hostname` in `cfg.Webhook.StateDir`; `ListenTLS(":443")`; route `POST /github/webhook` through `tsauth.Middleware(who, tsauth.NodeRule(cfg.Webhook.AllowedNodes, cfg.Webhook.AllowedTags), log)`; everything else 404.
- [ ] **Step 1: Write the failing tests** (use `os.MkdirTemp("", "fw")` for socket paths; Unix socket paths are limited to 108 bytes):
  - `TestVerifySignature`: valid; body changed; wrong secret; missing header; `sha1=` prefix; non-hex — only the first passes.
  - `TestParseNotice` (table): `pull_request` (number, action, head SHA), `push` (ref, head SHA from `after`), `check_run` and `check_suite` (head SHA), `workflow_run` (head SHA), `issues` (number), `installation` (no repo), `status` (sha). Repos lowercased.
  - `TestReceiverRejectsUnknownApp` (401, nothing forwarded); `TestReceiverRejectsBadSignature` (401); `TestReceiverRejectsLargeBody` (MaxBody 1024 → 413); `TestReceiverReturns502WhenServeDown` (socket path with no listener; returns within 4 seconds).
  - `TestReceiverToListenerEndToEnd`: a signed `pull_request` delivery reaches a `Listener` backed by a temp store; one event `github.pull_request` exists; the same delivery again adds no event; the test handler saw one notice.
  - `TestListenerRejectsOversizeAndInvalid`: a 5000-byte line and a notice with repo `../etc` are dropped without events.
- [ ] **Step 2: Run** — expect FAIL. **Step 3: Implement.** **Step 4: Run** `go test -race ./internal/webhook/ ./cmd/frosty/` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add webhook receiver process and serve-side notice listener"`.

### Task 5: `frosty caddy-ips`

**Files:**
- Create: `internal/caddyips/caddyips.go`, `internal/caddyips/caddyips_test.go`, `cmd/frosty/caddyips.go`, `docs/caddy.example`
- Modify: `cmd/frosty/main.go`

**Interfaces:**
- Produces: `func Fetch(ctx context.Context, apiURL string, hc *http.Client) ([]netip.Prefix, error)` (GET `/meta`, field `hooks`, every entry parsed with `netip.ParsePrefix`, empty list is an error); `func Render(prefixes []netip.Prefix, matcher string) ([]byte, error)` (`matcher` is `remote_ip` or `client_ip`); `func WriteIfChanged(path string, content []byte) (changed bool, err error)` (temp file in the same directory, `0644`, rename).
  Command: `frosty caddy-ips -out <path> [-matcher remote_ip|client_ip] [-reload "systemctl reload caddy"] [-api https://api.github.com]`. Runs the reload command (split with `strings.Fields`, no shell) only when the file changed.
  Rendered snippet, exactly (prefixes sorted, IPv4 first, one line):
  ```
  # Generated by frosty caddy-ips from GitHub's /meta hooks list. Do not edit.
  (github_hooks) {
  	@github_hooks {
  		method POST
  		path /github/webhook
  		remote_ip 140.82.112.0/20 192.30.252.0/22 2a0a:a440::/29
  	}
  }
  ```
  `docs/caddy.example` shows a site block that does `import github_hooks`, `handle @github_hooks { reverse_proxy https://frosty-hooks.<your-tailnet>.ts.net { header_up Host {upstream_hostport} } }`, `request_body { max_size 25MB }`, and `handle { respond 404 }`.
- [ ] **Step 1: Write the failing tests:** `TestFetchParsesHooks`; `TestFetchRejectsEmptyOrBad` (empty list; `"not-a-cidr"`); `TestRenderExact` (byte-for-byte against the block above for those three prefixes); `TestRenderClientIP`; `TestWriteIfChanged` (first write true, same content false, file mode 0644); `TestCommandKeepsFileOnFetchError` (existing file untouched, reload not run, exit 1).
- [ ] **Step 2: Run** — expect FAIL. **Step 3: Implement.** **Step 4: Run** — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add frosty caddy-ips for GitHub webhook IP ranges"`.

### Task 6: `frosty app-setup` (manifest flow)

**Files:**
- Create: `internal/github/manifest.go`, `internal/github/manifest_test.go`, `cmd/frosty/appsetup.go`, `cmd/frosty/appsetup_test.go`
- Modify: `cmd/frosty/main.go`, `README.md` (how to create the two Apps)

**Interfaces:**
- Produces: `func Manifest(name, webhookURL, redirectURL, callbackURL string) map[string]any`; `func (c *Client) ConvertManifest(ctx context.Context, code string) (ManifestResult, error)` (`POST /app-manifests/{code}/conversions`, no auth); `type ManifestResult struct{ ID int64; Slug, ClientID, ClientSecret, WebhookSecret, PEM, HTMLURL string; Owner string }` with redacting `String()`.
  Manifest values: `url` `https://github.com/bketelsen/frosty`; `hook_attributes` `{url: webhookURL, active: true}`; `redirect_url`; `callback_urls` `[callbackURL]`; `description` `Frosty delivery service (private)`; `public: false`; `request_oauth_on_install: false`; `setup_on_update: false`; `default_permissions` and `default_events` exactly as in Global Constraints.
  Command: `frosty app-setup -account <login> [-org] -name <app name> -webhook-url <url> -callback-url <https://frosty.<tailnet>.ts.net/github/callback> -out <dir>`. Listens on `127.0.0.1:0`, prints `Open http://127.0.0.1:<port>/ in your browser`, serves a page that auto-submits a form with the hidden `manifest` field to `<WebURL>/organizations/<account>/settings/apps/new?state=<state>` (with `-org`) or `<WebURL>/settings/apps/new?state=<state>`; `/callback` checks state, converts, writes `<dir>/<slug>.private-key.pem`, `<slug>.client-secret`, `<slug>.webhook-secret` (directory `0700`, files `0600`, refuses to overwrite), prints the `[[apps]]` TOML block (name, account, app_id, client_id, file names) and the install URL `<HTMLURL>/installations/new`, then exits 0.
- [ ] **Step 1: Write the failing tests:** `TestManifestPermissionsExact` (equal to the constraint map; no `workflows` key); `TestManifestEventsExact`; `TestConvertManifest` (fake); `TestAppSetupCallbackWritesFiles` (drive the handler with a fake GitHub; files exist with mode 0600; output contains `app_id = ` and the install URL; a wrong state gets 400 and writes nothing); `TestAppSetupRefusesOverwrite`.
- [ ] **Step 2: Run** — expect FAIL. **Step 3: Implement.** **Step 4: Run** `go test -race ./...` — expect PASS.
- [ ] **Step 5: Commit** `git commit -m "Add frosty app-setup using GitHub's App manifest flow"`.

### Task 7: Checks against real Apps (Claude, after Brian creates the Apps)

Not for the implementing agent. Once both Apps exist and one is installed on a sandbox repository, Claude runs these and records results in `docs/verification.md` (spec §18 items 1, 2, 4):
- [ ] A push with a narrowed `contents: write` installation token that adds `.github/workflows/probe.yml` is refused; record the exact error.
- [ ] An installation token reading `GET /repos/<public repo without the App>/issues`: record the status.
- [ ] Dismissing a review with `pull_requests: write` (`PUT /repos/{o}/{r}/pulls/{n}/reviews/{id}/dismissals`): record the status.
