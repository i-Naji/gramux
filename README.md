# Gramux

Connects Telegram accounts to agents over MCP. For now it only knows a scripted account.

## Run

Needs Go 1.27.

```sh
go build -o ./bin/gramux ./cmd/gramux
./bin/gramux token
```

Copy `config.example.json` to `config.json`, put the hash that `gramux token` printed in it, and start the service:

```sh
./bin/gramux serve --config config.json
```

The MCP endpoint is `http://127.0.0.1:8787/mcp`. Clients send the token as a bearer token. A token names the accounts it may use, its scopes and the chats it may read. The file holds only hashes.
