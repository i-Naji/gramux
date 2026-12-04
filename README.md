# Gramux

Connects Telegram accounts to agents over MCP. For now it only knows a scripted account, so there is something to build against without a real one.

## Build

Needs Go 1.27.

```sh
go build -o ./bin/gramux ./cmd/gramux
./bin/gramux chats
./bin/gramux read user:501
```
