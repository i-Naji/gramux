# Gramux

Connects your Telegram accounts to agents over MCP. You decide which chats an agent can read and who it can message.

## Quick start

Needs Go 1.27, and an API ID and hash from [my.telegram.org](https://my.telegram.org/apps). Set `TELEGRAM_API_ID` and `TELEGRAM_API_HASH` in your shell, then run setup for your client:

```sh
go build -o ./bin/gramux ./cmd/gramux
./bin/gramux setup --client claude   # or codex, cursor
```

Setup writes the configuration, registers the client and says what is left to do. Start the service with `./bin/gramux serve` and keep it running.

To let an agent read one more chat:

```sh
./bin/gramux access add claude --account main --chats user:123 --replace-access
```

Reading marks nothing as read. Sending is a separate permission with named recipients. `gramux help COMMAND` has the details of every command, and `gramux demo` works without an account.
