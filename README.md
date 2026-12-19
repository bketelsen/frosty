# Frosty

Frosty gives you a dashboard for following work you hand to an AI and deciding what runs and ships. The service will connect Claude or Codex to a work queue over MCP, run model work through Stageflow, and manage pull requests through GitHub Apps.

Slice 1 provides the Go service, owner-only access over Tailscale, SQLite storage, and a Work page with live activity. See the [design](docs/superpowers/specs/2026-12-19-frosty-design.md) and [roadmap](docs/superpowers/plans/2026-12-19-frosty-roadmap.md).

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

## Serve over Tailscale

Start with [the example configuration](docs/frosty.example.toml). Set your owner login, create the absolute data directory with write access for the service account, and enable MagicDNS and HTTPS on the tailnet. For first login, set `tailnet.auth_key_file` to a credential file or supply `TS_AUTHKEY`. Keep local configuration and credentials outside the repository.

```sh
./frosty serve -config /etc/frosty/frosty.toml
```

The release build has no `-dev-listen` flag. The dashboard admits only untagged devices belonging to the configured owner. Tag machines that run model-written code and restrict access with a Tailscale ACL.
