NODE_MAJOR := $(shell node -p "process.versions.node.split('.')[0]" 2>/dev/null)

.PHONY: build fmt template lint test verify check ci

## build: build ./frosty, the single static binary that deploy/ installs
build:
	CGO_ENABLED=0 go build -trimpath -o frosty ./cmd/frosty

fmt:
	gofmt -w .

## template: the template gate (agent symlinks, docs index, risk paths, action pins, corrections, README)
template:
	@if ! command -v node >/dev/null 2>&1; then echo "FAIL: make verify requires Node.js 22 or later and make; run: mise install"; exit 1; fi
	@if [ "$(NODE_MAJOR)" = "" ] || [ "$(NODE_MAJOR)" -lt 22 ]; then echo "FAIL: make verify requires Node.js 22 or later and make (found: $$(node --version 2>/dev/null || echo missing)); run: mise install"; exit 1; fi
	node scripts/check-template.mjs
	node --test --test-timeout=30000 test/*.test.mjs

lint:
	@test -z "$$(gofmt -l .)" || { echo "FAIL: gofmt needed:"; gofmt -l .; exit 1; }
	go vet ./...
	golangci-lint run ./...

## test: unit and integration tests against fake GitHub and Stageflow; no network, no tokens
test:
	go test -race ./...
	go test -tags devmode ./cmd/frosty/

verify: template lint test
	CGO_ENABLED=0 go build -o /dev/null ./cmd/frosty

check: verify

ci: verify
	@if [ -n "$(BASE)" ]; then node scripts/check-corrections.mjs --base "$(BASE)"; fi

# Hooks of installed add-ons (see addons/).
-include changelog.mk
