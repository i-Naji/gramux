# Gramux

Connects Telegram accounts to agents over MCP. For now it only knows a scripted account, so there is something to build against without a real one.

## Run

Needs Go 1.27.

```sh
go build -o ./bin/gramux ./cmd/gramux
./bin/gramux serve
```

The MCP endpoint is `http://127.0.0.1:8787/mcp`. It has two tools, `chats` and `read`. There is no access control yet: do not put it on a network.
