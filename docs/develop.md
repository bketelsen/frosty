# Develop Frosty

[Back to the documentation index](README.md).

## Tools

[mise](https://mise.jdx.dev) installs the pinned tools: Go from `go.mod`,
Node.js for the template gate, and golangci-lint.

```sh
mise install
make ci
```

`make verify` runs the template gate (`scripts/check-template.mjs` and the
Node tests), `gofmt`, `go vet`, golangci-lint, the Go tests with `-race`, the
development-build tests, and a static build. `make ci BASE=origin/main` also
checks the corrections records against the base, as CI does. The tests use
fakes for the tailnet, GitHub, the Stageflow Host, sudo and passkeys; they need
no network and no credentials.

## Build

```sh
make build
./frosty version
```

`make build` writes a static binary, `./frosty`, the one the
[deploy guide](deploy.md) installs.

## Run locally

The development build uses a fixed owner identity on loopback and no
tailnet. Use it only on a trusted machine.

```sh
go build -tags devmode -o /tmp/frosty-dev ./cmd/frosty
dir=$(mktemp -d)
printf 'owner_login = "you@github"\ndata_dir = "%s"\n' "$dir" > "$dir/frosty.toml"
/tmp/frosty-dev serve -config "$dir/frosty.toml" -dev-listen localhost:8099
```

Open <http://localhost:8099/> and press Ctrl+C to stop the server. The release
build has no `-dev-listen` flag.
