# Gramux

Gramux lets an AI agent read and use your Telegram, within limits you set. It works with Claude Code, Codex, Cursor and other MCP clients.

> **You:** What did I miss in the climbing group since yesterday?
>
> **Agent:** 34 messages. Sara moved Saturday's trip to 8:00 and asked twice who has a second rope. You haven't answered her. The messages are still unread.

It runs on your own computer as a small service that connects to Telegram when needed. Your agent talks to the service and never gets your Telegram login.

## What you control

- Each agent gets its own access. You choose the accounts, the chats it may read and the chats it may write to.
- An agent that can list chats sees all of them: names, usernames, unread counts and last activity. It reads messages only in the chats you name.
- Reading leaves messages unread.
- Sending needs its own permission. You can also have sends, edits and deletions wait until you approve them on your phone.
- Every write and every refused call is logged, without the message text.

What the agent reads goes to the company that runs its model, like anything else you show it. Gramux also can't protect you from a program that runs as you: such a program can read the token files and change the configuration.

With a bot of your own, an agent can ask you a question on Telegram, and you can answer the permission prompts of Claude Code and Codex there. See [your own bot](docs/owner-bot.md).

## Install

```sh
go install github.com/i-Naji/gramux/cmd/gramux@latest
```

This needs Go 1.27 and puts `gramux` in `~/go/bin`. If your shell doesn't find it, add that folder to your `PATH`.

<details>
<summary>Build from a clone</summary>

```sh
git clone https://github.com/i-Naji/gramux
cd gramux
go install ./cmd/gramux
```

</details>

<details>
<summary>Download a release</summary>

Take the archive for your computer from the [releases page](https://github.com/i-Naji/gramux/releases), or let the shell pick it. It installs only if the checksum is right:

```sh
version=0.1.1
platform="$(uname -s | tr A-Z a-z)_$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')"
archive="gramux_${version}_$platform.tar.gz"
base="https://github.com/i-Naji/gramux/releases/download/v$version"
curl -fLO "$base/$archive" &&
  curl -fLO "$base/checksums.txt" &&
  grep " $archive\$" checksums.txt | shasum -a 256 --check &&
  tar -xzf "$archive" gramux &&
  sudo install gramux /usr/local/bin/gramux
```

In PowerShell, take the `.zip` from the releases page, unpack it and put `gramux.exe` in a folder on your `PATH`.

The program isn't signed, so your system may refuse to open a copy that a browser downloaded. The commands above avoid that.

</details>

Then try it on made-up chats, without an account:

```sh
gramux demo
```

## Connect your Telegram

Follow the [first steps](docs/start.md). You get an API ID from Telegram, answer a few questions in `gramux setup` and scan a QR code. It ends with your agent summarizing your Saved Messages.

`gramux setup` connects Claude Code, Codex or Cursor for you. To add one later, give it its own access first. Here Codex may read your Saved Messages:

```sh
gramux access add codex --account main --chats me
gramux mcp add codex
```

`gramux mcp add manual --access NAME` prints the settings for other clients.

## Disconnect

This removes Gramux from the client and deletes the client's access:

```sh
gramux mcp remove claude --revoke
```

To end the Telegram login too, run `gramux logout`, or end the session in Telegram under Settings → Devices.

## Documentation

- [First steps](docs/start.md)
- [Agents and permissions](docs/agents.md): what an agent may do, clients, limits, the log
- [Your own bot](docs/owner-bot.md): approvals, questions, permission prompts, alerts
- [Tools](docs/tools.md): what agents can call
- [Accounts](docs/accounts.md): sign in, import a session, add bots
- [Remote clients](docs/remote.md): claude.ai and ChatGPT
- [Running Gramux](docs/operations.md): as a service, backups, troubleshooting
- [Development](docs/development.md)

Before 1.0, tool names and settings can still change. The [changelog](CHANGELOG.md) says what did. Please report security problems [privately](SECURITY.md).

Gramux isn't affiliated with Telegram.

## License

[MIT](LICENSE)
