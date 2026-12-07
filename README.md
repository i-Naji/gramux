# Gramux

Connects your Telegram accounts to agents over MCP. You decide which chats an agent can read.

## Run

Needs Go 1.27, and an API ID and hash from [my.telegram.org](https://my.telegram.org/apps).

```sh
go build -o ./bin/gramux ./cmd/gramux
./bin/gramux token
```

Copy `config.example.json` to `config.json` and put the hash that `gramux token` printed in it. Set `engine` to `gotd` for a real account, or leave `fixture` to try it offline. Then start the service:

```sh
export TELEGRAM_API_ID=... TELEGRAM_API_HASH=...
./bin/gramux serve --config config.json
```

In a second terminal, connect the account by scanning a QR code:

```sh
GRAMUX_TOKEN=... ./bin/gramux login --account main --config config.json
```

The MCP endpoint is `http://127.0.0.1:8787/mcp`. A session file is a login to the account: keep the `sessions` directory private.
