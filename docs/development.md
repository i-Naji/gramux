# Building and testing Gramux

[Gramux](../README.md)

## Build from source

Use Go 1.27. The Go tool downloads the dependencies pinned in [go.mod](../go.mod).

```sh
make build
./bin/gramux version
./bin/gramux demo
```

The demo uses scripted data. It requires no Telegram account.

## Try MCP offline

Run the following commands from the same directory. The demo uses its own config, database and token files. Choose an unused port if 8788 is busy.

```sh
export GRAMUX_CONFIG="$HOME/.config/gramux/demo/config.json"
./bin/gramux setup --fixture --non-interactive --listen 127.0.0.1:8788
./bin/gramux serve
```

In another terminal in the same directory, check the eight read-only tools and register a separate demo server.

```sh
export GRAMUX_CONFIG="$HOME/.config/gramux/demo/config.json"
./bin/gramux doctor
./bin/gramux mcp add codex --access agent --name telegram-demo
```

Start a new agent session and ask it to use the demo.

> Use telegram-demo to show me the last five messages from user:501.

You should see messages from Alice. Reading `user:502` should return `forbidden`. Run `./bin/gramux mcp remove codex --name telegram-demo --access agent` when finished, stop the server with Ctrl-C, and unset `GRAMUX_CONFIG` in both terminals.

## Verify locally

`make check` is the gate for every change. It runs these in order:

| Step | What it does |
|---|---|
| `make fmt` | fails if `gofmt -l *.go cmd internal` lists a file |
| `make vet` | `go vet ./...` |
| `make lint` | `golangci-lint run ./...` with [.golangci.yml](../.golangci.yml) |
| `make test` | `go test -race -count=1 ./...` |

Lint must report 0 issues. It needs golangci-lint v2 and stops with an older one (the config was written for 2.15). The config keeps the standard linters and lists each exclusion with its reason.

`make vuln` runs `govulncheck`, at the version the Makefile names, over the module and the Go toolchain. It needs network access and is not part of `make check`, because a new advisory can appear at any time. Read its findings, then update the module or Go release that the advisory names.

The command tests in `cmd/gramux` cover the user journey with temporary homes, paths containing spaces and fake `codex`/`claude` executables:

- setup prompts, invalid answers and end of input
- reruns, conflicts, file modes and backups
- registration and removal
- skill installation
- an isolated loopback service for status, doctor and the stdio launcher
- hook cards, Persian text, permission decisions and the setup offer

They never touch real client settings or Telegram.

Run the hook tests without a live client or Telegram connection.

```sh
go test ./cmd/gramux -run 'TestHook|TestSetupOffersHook|TestACommandInDisguise'
go test ./internal/app -run 'TestOwnerCard|TestPlainQuestion|TestAskTheOwner'
```

`gramux service` has a test against the real launchd, systemd or Task Scheduler. It installs a service called `gramux-selftest` for scripted data, restarts, kills and uninstalls it, and leaves a `gramux` service alone. Run it after changes there, on each system:

```sh
make build
GRAMUX_TEST_SERVICE="$PWD/bin/gramux" go test ./cmd/gramux -run TestTheRealServiceManager -v
```

Other command tests need permission to bind a local TCP listener.

## Releasing

A pushed tag such as `v0.1.0` starts the [release workflow](../.github/workflows/release.yml). It runs the checks, builds the archives with [GoReleaser](../.goreleaser.yaml), adds checksums, SBOMs and a build attestation, and publishes the release with the notes for that version from the [changelog](../CHANGELOG.md).

1. Add a section for the version to `CHANGELOG.md` and push to `main`.
2. Wait for CI to pass.
3. `git tag -a v0.1.0 -m "Gramux 0.1.0"` and `git push origin v0.1.0`.
4. When the release is out, put the new `url` and `sha256` in `Formula/gramux.rb` of [homebrew-tap](https://github.com/i-Naji/homebrew-tap).

To try the packaging without publishing, install GoReleaser and Syft and run `make snapshot`. The archives are then in `dist/`.
