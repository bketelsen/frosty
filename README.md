# Frosty

Frosty gives you a dashboard for following work you hand to an AI and deciding what runs and ships. The service will connect Claude or Codex to a work queue over MCP, run model work through Stageflow, and manage pull requests through GitHub Apps.

Slice 1 provides the Go service, owner-only access over Tailscale, SQLite storage, and a Work page with live activity. See the [design](docs/superpowers/specs/2026-12-19-frosty-design.md) and [roadmap](docs/superpowers/plans/2026-12-19-frosty-roadmap.md).

## Draft a task

Use `save_draft` with a draft name, specification, acceptance check and a Conventional Commits title such as `feat(textutil): add Capitalize`. Keep the title on one line, at most 72 characters, with no final period. Frosty uses it for both the PR title and the commit message. The draft name still identifies the draft in `submit_batch`.

## Build

Use Go 1.27.4 or later.

```sh
CGO_ENABLED=0 go build ./cmd/frosty
./frosty version
```

## Run locally

The development build uses a fixed owner identity on loopback. Only use it on a trusted development machine.

```sh
go build -tags devmode -o /tmp/frosty-dev ./cmd/frosty
dir=$(mktemp -d)
printf 'owner_login = "you@github"\ndata_dir = "%s"\n' "$dir" > "$dir/frosty.toml"
/tmp/frosty-dev serve -config "$dir/frosty.toml" -dev-listen localhost:8099
```

Open <http://localhost:8099/> and press Ctrl+C in the terminal to stop the server.

## Deploy

[docs/deploy.md](docs/deploy.md) sets up Frosty on a Stageflow VM and a Caddy VM with systemd, Tailscale, the GitHub Apps and backups. After the first start, work through [docs/verification.md](docs/verification.md).

## Serve over Tailscale

Start with [the example configuration](docs/frosty.example.toml). Set your owner login, create the absolute data directory with write access for the service account, and enable MagicDNS and HTTPS on the tailnet. For first login, set `tailnet.auth_key_file` to a credential file or supply `TS_AUTHKEY`. Keep local configuration and credentials outside the repository.

```sh
./frosty serve -config /etc/frosty/frosty.toml
```

The release build has no `-dev-listen` flag. The dashboard admits only untagged devices belonging to the configured owner. Tag machines that run model-written code and restrict access with a Tailscale ACL.

## Set up both GitHub Apps

Create one private App for your organization and one for your personal account. Pick a distinct App name for each. Both Apps can use the same public webhook URL and dashboard OAuth callback URL. Replace the example accounts and hosts below with your own.

```sh
credentials="$HOME/.local/share/frosty/app-credentials"
webhook_url='https://hooks.example.com/github/webhook'
callback_url='https://frosty.your-tailnet.ts.net/github/callback'

./frosty app-setup -account example-org -org -name 'Frosty Example Org' \
  -webhook-url "$webhook_url" -callback-url "$callback_url" -out "$credentials"

./frosty app-setup -account example-user -name 'Frosty Example User' \
  -webhook-url "$webhook_url" -callback-url "$callback_url" -out "$credentials"
```

For each command, open the printed loopback URL in a browser on the machine running the command. Sign in with the account that owns the personal App or has permission to create Apps for the organization. Confirm creation, then follow the printed installation URL and select the repositories Frosty should access.

Copy both printed `[[apps]]` blocks into your local configuration. Set `github.user_login` to the personal GitHub login you will use to link both Apps. Keep the generated files outside the repository. The setup directory and credential files have modes `0700` and `0600`.

Set the same absolute `webhook.socket` path for `frosty serve` and `frosty webhook`, and create its parent directory before startup. It must be writable by `serve` and traversable by both services. For separate service users, give both access to the socket through a shared group and a setgid parent directory so the socket inherits that group. If you use systemd credentials, supply the private keys and client secrets to `serve`, and the webhook secrets to `webhook`. Use the matching relative credential names in the `[[apps]]` blocks. See [the example configuration](docs/frosty.example.toml) and [the Caddy example](docs/caddy.example) for the webhook proxy and allowlist.

Start `frosty serve` and `frosty webhook` with their local configuration. Open the dashboard over Tailscale, go to **Settings**, and click **Link** for each App. Authorize both with the configured GitHub login.
