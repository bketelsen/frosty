# Deploying Frosty

This guide sets up Frosty on two machines: the **Stageflow VM**, which runs the Stageflow Host, `frosty serve` and `frosty webhook`, and the **Caddy VM**, which exposes one webhook route to the internet. Both are on your tailnet. Replace every example name (`you@github`, `<tailnet>`, `hooks.example.com`, `stageflow`) with your own. Keep your real configuration and credentials out of this repository.

The files referenced here are in [`deploy/`](../deploy).

## What runs where

| Machine | Process | Reached by |
|---|---|---|
| Stageflow VM | Stageflow Host, bound to loopback | `frosty serve` only, with a drive token |
| Stageflow VM | `frosty serve` as tsnet node `frosty`: dashboard, `/mcp`, worker, SQLite, all secrets except webhook secrets | your devices over the tailnet |
| Stageflow VM | `frosty webhook` as tsnet node `frosty-hooks`: verifies GitHub signatures, forwards notices over a Unix socket | the Caddy VM only |
| Caddy VM | Caddy site for `POST /github/webhook`, limited to GitHub's hook IP ranges | GitHub |
| Caddy VM | `frosty caddy-ips` daily timer | — |

## 1. Tailnet

1. In the Tailscale admin console, enable MagicDNS and HTTPS certificates.
2. Merge [`deploy/tailscale/policy.example.hujson`](../deploy/tailscale/policy.example.hujson) into your policy, with your login and tag names.
3. **Tag both VMs** (Machines → the machine → Edit ACL tags): `tag:stageflow` for the Stageflow VM and `tag:caddy` for the Caddy VM. A machine logged in as you carries your identity, so any script on it, including a stage running model-written code, could reach the dashboard as you. Frosty refuses every tagged node on the dashboard, so tagging closes that path.
4. Create two auth keys, one tagged `tag:frosty` and one tagged `tag:frosty-hooks`. They are used once, on first start; afterwards each node keeps its state in its state directory. Both `frosty serve` and `frosty webhook` refuse to start on a node that joined untagged: such a node carries your identity, and the dashboard would admit it as you. If a node joined untagged, tag it under Machines → Edit ACL tags and restart the unit.

## 2. Binary

CI publishes every push to `main` as the rolling `dev` prerelease, with a build-provenance attestation. Download it, check that CI built it on `main`, and install it on both VMs:

```sh
gh release download dev --repo bketelsen/frosty --pattern frosty-linux-amd64
gh attestation verify frosty-linux-amd64 --repo bketelsen/frosty \
  --signer-workflow bketelsen/frosty/.github/workflows/ci.yml --source-ref refs/heads/main
sudo install -o root -g root -m 0755 frosty-linux-amd64 /usr/local/bin/frosty
```

Or build it yourself. Set the version to the commit, which [updates](#10-updates) need:

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(git rev-parse --short=12 HEAD)" -o frosty ./cmd/frosty
sudo install -o root -g root -m 0755 frosty /usr/local/bin/frosty
```

The binary must be owned by root and not writable by any Frosty account, because the sudoers rule below runs it as the stage account.

## 3. Stageflow Host

Frosty drives a pinned engine build of Stageflow (branch `frosty-engine` of the fork). Install it as you install Stageflow today, bound to `127.0.0.1`, then add the drop-in:

```sh
sudo install -d /etc/systemd/system/stageflow.service.d /etc/stageflow
sudo install -m 0644 deploy/stageflow/frosty.conf /etc/systemd/system/stageflow.service.d/frosty.conf
sudo install -m 0600 -o stageflow /dev/null /etc/stageflow/control-token
openssl rand -hex 32 | sudo tee /etc/stageflow/control-token >/dev/null
sudo systemctl daemon-reload && sudo systemctl restart stageflow
```

The drop-in raises the run limit to 6, turns on stateless MCP, registers Frosty's checkout root, and requires the drive token. Do not set a per-project run limit: every Frosty checkout shares one project root, and that limit rejects runs instead of queueing them.

The stage account must not be in the `adm` or `systemd-journal` groups: the passkey setup code (step 8) is printed to Frosty's journal.

## 4. Accounts, directories and sudo

```sh
sudo useradd --system --home-dir /var/lib/frosty --shell /usr/sbin/nologin frosty
sudo useradd --system --home-dir /var/lib/frosty-hooks --shell /usr/sbin/nologin frosty-hooks
sudo install -d -m 0750 -o root -g frosty /etc/frosty
sudo install -d -m 0700 -o root -g root /etc/frosty/credentials
sudo install -m 0440 deploy/sudoers/frosty /etc/sudoers.d/frosty
sudo visudo -c
```

Edit `/etc/sudoers.d/frosty` if your stage account is not `stageflow`. The rule allows exactly one thing: `frosty stagehelper` as the stage account. `stagehelper` only writes under `<project root>/.frosty/` and receives commits as a bundle on stdin, so the stage account never reads Frosty's data or holds a GitHub credential.

The Stageflow Host's project root must exist, owned by the stage account. The systemd units assume `/srv/stageflow/projects`; change `ReadWritePaths` in `frosty-serve.service` and `STAGEFLOW_ENSURE_PROJECT_ROOTS` in the drop-in if yours differs.

## 5. GitHub Apps

Create one private App for your organization and one for your personal account, each with a distinct name. Both use the same webhook URL and dashboard callback URL. Run `frosty app-setup` on a machine with a browser:

```sh
credentials="$HOME/.local/share/frosty/app-credentials"
webhook_url='https://hooks.example.com/github/webhook'
callback_url='https://frosty.<tailnet>.ts.net/github/callback'

frosty app-setup -account example-org -org -name 'Frosty Example Org' \
  -webhook-url "$webhook_url" -callback-url "$callback_url" -out "$credentials"

frosty app-setup -account example-user -name 'Frosty Example User' \
  -webhook-url "$webhook_url" -callback-url "$callback_url" -out "$credentials"
```

For each command, open the printed loopback URL in a browser on that machine. Sign in with the account that owns the personal App, or that may create Apps for the organization, and confirm. Then follow the printed installation URL and select the repositories Frosty should work on.

Each command prints an `[[apps]]` block for step 6 and writes the App's private key, client secret and webhook secret under `$credentials` (directory `0700`, files `0600`). Move those files to `/etc/frosty/credentials/` in step 6, then delete the copies. Set `github.user_login` to the personal GitHub login you will link both Apps with.

## 6. Configuration and credentials

Copy [`docs/frosty.example.toml`](frosty.example.toml) to `/etc/frosty/frosty.toml` (mode `0640`, group `frosty`) and fill it in:

- `owner_login`: your Tailscale login.
- `[mcp].allowed_nodes`: the machine names of the devices where Claude or Codex run. To let one agent connection send Frosty PRs back without you copying its comments, see [Delegate send-back](delegation.md); it is off until you run `frosty delegate enable`.
- `[webhook].allowed_tags = ["tag:caddy"]`, and `allowed_nodes = []` once the Caddy VM is tagged.
- `[stageflow].mcp_url = "http://127.0.0.1:<port>/mcp"`, `project_root`, `stage_account`.
- One `[[apps]]` block per App, printed by `frosty app-setup`.
- Credential settings hold **systemd credential names**, not paths: `tailnet.auth_key_file = "frosty-auth-key"`, `webhook.auth_key_file = "hooks-auth-key"`, `stageflow.token_file = "stageflow-token"`, and per App `private_key_file`, `client_secret_file`, `webhook_secret_file`.

Put each secret in `/etc/frosty/credentials/` (root, mode `0600`) under the names used in [`frosty-serve.service`](../deploy/systemd/frosty-serve.service) and [`frosty-webhook.service`](../deploy/systemd/frosty-webhook.service). The Stageflow token is a copy of `/etc/stageflow/control-token`. systemd passes each process only the credentials its unit lists: the webhook receiver gets its auth key and the webhook secrets, nothing else.

### Slow CI in one repository

A draft PR's CI ends as `ci_failed` after `limits.ci_timeout`. If a repository's normal CI takes longer, give it its own draft wait, from `5m` to `12h`, with room for runner queueing ([ADR-0030](adr/0030-set-the-draft-ci-wait-per-repository.md)):

```toml
[draft_ci_timeouts]
"example-org/images" = "3h"
```

Then run `sudo systemctl restart frosty-serve`. The new wait applies to PRs already in CI, counted from when their current head entered CI. For a PR that already timed out, use **Recheck CI**. Other repositories and the merge wait (45 minutes at most) don't change.

Add the table only once the installed build supports it, and remove it before you go back to an older build: an older build rejects the unknown setting in serve, webhook and backup. Verify all three use a compatible build before adding the table.

## 7. Caddy VM

1. Copy the binary to `/usr/local/bin/frosty` as in step 2.
2. Generate the GitHub ranges snippet once: `sudo frosty caddy-ips -out /etc/caddy/github-hooks.caddy`.
3. Add the site block from [`docs/caddy.example`](caddy.example) to your Caddyfile, with your public hostname and `frosty-hooks.<tailnet>.ts.net`. Use the `client_ip` matcher with `trusted_proxies` only if another proxy sits in front of Caddy.
4. Install the daily refresh:

```sh
sudo install -m 0644 deploy/systemd/frosty-caddy-ips.service deploy/systemd/frosty-caddy-ips.timer /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now frosty-caddy-ips.timer
```

## 8. Start Frosty

On the Stageflow VM:

```sh
sudo install -m 0644 deploy/systemd/frosty-serve.service deploy/systemd/frosty-webhook.service \
  deploy/systemd/frosty-backup.service deploy/systemd/frosty-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now frosty-serve frosty-webhook frosty-backup.timer
sudo journalctl -u frosty-serve -b | grep 'Passkey setup code'
```

Then, from your own device:

1. Open `https://frosty.<tailnet>.ts.net/settings/passkeys` and register a passkey with the setup code. The code stops working once the first passkey exists. Register a second passkey (for example a hardware key) as a spare.
2. Open **Settings** and click **Link** for each App, signing in to GitHub with the account in `github.user_login`.
3. After both nodes have joined, set `tailnet.auth_key_file` and `webhook.auth_key_file` to `""`, delete the two auth key credentials and their `LoadCredential` lines, and restart both units. Node state is kept in `/var/lib/frosty/tsnet` and `/var/lib/frosty-hooks/tsnet`.
4. Add Frosty to Claude Code or Codex as an MCP server at `https://frosty.<tailnet>.ts.net/mcp`, from a device listed in `[mcp].allowed_nodes`.

## 9. Backups

`frosty-backup.timer` writes a consistent snapshot daily to `/var/lib/frosty/backups/` and keeps the latest 14. You can also run one by hand at any time, even while Frosty is running:

```sh
sudo -u frosty frosty backup -config /etc/frosty/frosty.toml -out /var/lib/frosty/backups/manual.db
```

Before applying pending migrations, `frosty serve` writes `premigrate-<from>-to-<to>-<UTC time>.db` to `/var/lib/frosty/backups`. `frosty-backup.service` does not prune those files, because it prunes only `frosty-*.db`.

A snapshot contains GitHub refresh tokens and passkey public keys. Keep it owner-only, and encrypt it if you copy it off the machine. To restore, stop `frosty-serve`, replace `/var/lib/frosty/frosty.db` with the snapshot (owner `frosty`, mode `0600`), delete `frosty.db-wal` and `frosty.db-shm` if present, and start it again. Mirrors and tsnet state need no backup: mirrors are fetched again, and a lost node can rejoin with a new tagged auth key.

## 10. Updates

`frosty-update.timer` keeps the Stageflow VM on the newest build of `main`
([ADR-0017](adr/0017-deploy-main-from-a-verified-rolling-dev-release.md)). Every
five minutes it reads the `dev` prerelease of the repository named in the
unit's `FROSTY_UPDATE_REPO`. When the release targets another commit, it
downloads the binary and verifies its build provenance offline: CI's
`.github/workflows/ci.yml` on `refs/heads/main` must have built it. It installs
the build only if the attested commit is ahead of the installed one.

An update succeeds only if the restart command succeeds and `frosty-serve`
and `frosty-webhook` are both active 20 seconds later. If either check fails,
the updater restores the previous binary, records the failed commit so it is
skipped, and applies the same restart and active checks to the restored
binary. The updater exits nonzero even if both services recover. Check
`journalctl -u frosty-update` to see whether the fallback recovered both
units or needs manual recovery. These checks measure systemd unit state, not
whether the dashboard or webhook handling works end to end.

Fallback replaces only the binary. It does not undo schema migrations,
restore a database snapshot, or revert configuration, unit files or
credentials. If the new binary applied migrations the previous one doesn't
know about, `frosty-serve` refuses to open the database (`inconsistent
migration history`). `frosty-webhook` can still be active and return 502 when
it cannot forward to `frosty-serve`. Configuration that is incompatible with
the previous binary can also prevent recovery.

For manual recovery, stop `frosty-update.timer` and check the affected service
journals. If the failure is a schema mismatch, identify the compatible
`premigrate-*.db` snapshot taken just before the failed update in
`/var/lib/frosty/backups`, or use the last compatible snapshot from before the
update. Restore it as described in [Backups](#9-backups). Changes made after
that snapshot are lost. If the problem is configuration, restore compatible
configuration instead. Verify both services work before starting
`frosty-update.timer` again. The failed commit stays skipped while the release
still targets it; a newer `main` build can be tried once updates resume.

### Builds that store unconfirmed label requests

[PR #89](https://github.com/bketelsen/frosty/pull/89) adds no migration, but
stores a new value, `2`, in `pull_requests.ready_label` for a `ready-for-human`
request whose outcome is unconfirmed. Builds before
[PR #90](https://github.com/bketelsen/frosty/pull/90) read it as a boolean:
after a fallback they can add the label again, or clear the value before the
late request lands. Builds with PR #90 leave it alone.

- **Upgrade in two steps.** Never deploy PR #89 onto a build without PR #90.
  Merge and deploy PR #90 first. Merge PR #89 only after `frosty version` on
  the server names a commit that contains PR #90 and both services are active.
  If both land between two updater runs, the server skips PR #90's build, and
  the fallback is the unsafe older one.
- **Only the one-step fallback is covered.** Do not go back to a build without
  PR #90 while any row holds `2`.
- **After a fallback to PR #90's build,** Frosty's labeler does nothing for a
  PR that holds `2`, so its label can be missing or out of date until a build
  with PR #89 runs again. An update of the PR still removes the label before
  the push. The label is a signal only: it never approves or merges anything.

### Install the updater

```sh
sudo install -o root -g root -m 0755 deploy/update/frosty-update /usr/local/libexec/frosty-update
sudo install -m 0644 deploy/systemd/frosty-update.service deploy/systemd/frosty-update.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now frosty-update.timer
sudo journalctl -u frosty-update   # what it installed, skipped or refused
```

It needs `curl`, `jq` and a `gh` that supports `gh attestation verify --bundle`, and no GitHub credentials. The installed binary must report its commit in `frosty version`, as release builds do. To stay on a build, stop the timer. The script and its units do not update themselves: install them again when they change.

The Caddy VM runs only `frosty caddy-ips`. Update it by hand as in [step 2](#2-binary).

## 11. Check it

Work through [`docs/verification.md`](verification.md) after the first start. It lists the checks that need the real tailnet, GitHub, Stageflow Host, stage account and passkeys, none of which the test suite can cover.

## Troubleshooting

- **The dashboard refuses you.** You are on a tagged device, or `owner_login` does not match your Tailscale login exactly.
- **`/mcp` refuses Claude.** The device's machine name is not in `[mcp].allowed_nodes`, or the request carries an `Origin` header (browsers are refused on purpose).
- **`send_back` says it is not available to this connection.** Delegation is off or revoked, the credential is missing or wrong, or the request came from a node other than the pinned one. See [Delegate send-back](delegation.md).
- **Checkouts fail with a sudo error.** Run `sudo -u frosty sudo -n -l` to see the rule; check the binary path in the sudoers file. If sudo reports a read-only file system, add its state directory (for example `/run/sudo`) to `ReadWritePaths` in `frosty-serve.service`. Do not add `NoNewPrivileges` or seccomp-based options to that unit: they block sudo.
- **`private_key_file ... must not be readable`.** A key given by path must have mode `0600` or `0400`. Keys given as systemd credential names are accepted as systemd delivers them (`0440` with an ACL).
- **A new repository is missing from Settings or `save_target`.** Frosty syncs each App's installed repositories at startup, every hour, and when an `installation` or `installation_repositories` webhook arrives. Before webhooks work, restart `frosty-serve` to sync at once.
- **Webhooks never arrive.** Check GitHub's delivery log for the App, then `journalctl -u frosty-webhook`. A 403 from `frosty-hooks` means the request did not come from an allowed Caddy node, and a 404 means it was not a POST to `/github/webhook`; a 401 means an unknown App ID or a wrong webhook secret.
