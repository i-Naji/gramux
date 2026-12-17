# Public tree report

`story` keeps the public feature history as small, human-written commits. The
last commits finish a clean public tree. Its source starts with SQLite schema
version 1 and refuses another version without changing the file. The
migration command and migration files, upgrade-created database copies, the
upkeep schema marker, legacy retention aliases, numbered OAuth consent buttons,
and compatibility-only approval data are absent. The help text and schema
comments no longer describe the removed database history.

The Windows approval staging failure was fixed by retrying temporary-copy
cleanup while a scanner still has a closed file open. Light-account waits now
check at a steady half-second interval. The focused approval-limit test passed
20 times on this host. Windows cross-compilation and vet passed.
The GitHub Actions Windows-latest failure could not be replayed locally.

Checks completed on the final tree

- `gofmt -l cmd internal`
- `go test ./...`
- `go build ./...`
- `go vet ./...`
- `GOOS=windows GOARCH=amd64 go vet ./...`
- `GOOS=linux GOARCH=amd64 go vet ./...`
- `GOOS=windows GOARCH=amd64 go build ./...`
- `go test ./internal/app -run '^TestOnlySoManyRequestsOfAnAccessWait$' -count=20`
- `go test ./internal/engine/gotd -count=1`
- `golangci-lint run`

The forbidden tree paths and predecessor-specific strings were searched after
the final edits. No tag or release was created. No live Telegram account, token,
session, or database was changed. The user's existing version-17 database was
not opened or modified. The public build will refuse it until a separate,
explicit conversion plan exists.
