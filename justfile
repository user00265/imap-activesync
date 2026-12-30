# justfile — the single source of truth for build / verify / run.
# Prefer these recipes over invoking go / gofmt / golangci-lint / goreleaser
# directly (see AGENTS.md).

set shell := ["bash", "-c"]

# List available recipes.
default:
    @just --list

# Single verification gate: gofmt -s, golangci-lint (govet + curated linters),
# and a `go generate` pass. Never run these as separate steps elsewhere.
check:
    @echo "==> gofmt -s"
    @fmtout="$(gofmt -l -s $(find . -name '*.go' -not -path './third_party/*'))"; if [ -n "$fmtout" ]; then echo "needs gofmt -s:"; echo "$fmtout"; exit 1; fi
    @echo "==> go generate"
    go generate ./...
    @echo "==> golangci-lint"
    golangci-lint run

# Tests: run the full suite twice with the cache disabled (-count=1) — once
# normally (fast, plain failures), then under the race detector. -count=1 means a
# green run always reflects the current tree, never a stale cached pass.
test:
    @echo "==> go test (no cache)"
    go test -count=1 ./...
    @echo "==> go test -race (no cache)"
    go test -race -count=1 ./...

# Snapshot build via goreleaser; its before-hooks run go generate, just check, just test.
# --skip=docker keeps local builds binary-only (no Docker/buildx needed); the
# container image is built & pushed in CI on release tags (.github/workflows/release.yml).
build:
    goreleaser release --clean --snapshot --skip=docker

# Run the daemon locally. Pass flags after `--`, e.g. `just run -- -log-level debug`.
run *ARGS:
    go run ./cmd/imap-activesync {{ARGS}}

# Tidy module dependencies.
tidy:
    go mod tidy

# Report per-package and total statement coverage.
cover:
    @prof="$(mktemp)"; trap 'rm -f "$prof"' EXIT; \
    go test -count=1 -coverprofile="$prof" ./... && \
    go tool cover -func="$prof" | tail -n 1
