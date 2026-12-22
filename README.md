# Gramux

[![Release](https://img.shields.io/github/v/release/i-Naji/gramux)](https://github.com/i-Naji/gramux/releases/latest)
[![CI](https://github.com/i-Naji/gramux/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/i-Naji/gramux/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/github/license/i-Naji/gramux)](LICENSE)

Gramux connects Claude Code, Codex, Cursor and other MCP clients to your Telegram. You choose which chats each agent may read and write to, and you can have it ask you before it sends anything. Your Telegram login stays on your computer.

![An agent sums up a group chat, saves a file and sends another one after the person approves it in Telegram. It is refused a chat that isn't allowed.](https://vhs.charm.sh/vhs-22ur5W4liZCr8535xTytHn.gif)

## What you can ask

- "What did I miss in the climbing club since yesterday?"
- "Find the message where Sara sent the address."
- "Draft a reply to Tom, but don't send it."
- "Save the PDF from the last message."

The agent can do this only in the chats you allow. You decide separately whether it may save files or send messages.

## Install

On macOS, with [Homebrew](https://brew.sh):

```sh
brew install i-Naji/tap/gramux
```

On macOS or Linux, without Homebrew:

```sh
curl -fsSL https://raw.githubusercontent.com/i-Naji/gramux/main/install.sh | sh
```

On Windows, in PowerShell:

```powershell
irm https://raw.githubusercontent.com/i-Naji/gramux/main/install.ps1 | iex
```

The scripts ([install.sh](install.sh), [install.ps1](install.ps1)) download the newest release, check its checksum and install it for your user only. To update, run the same command again, or `brew upgrade gramux`.

<details>
<summary>With Go, from a clone, or by hand</summary>

With Go 1.27. This puts `gramux` in `~/go/bin`. If your shell doesn't find it, add that folder to your `PATH`.

```sh
go install github.com/i-Naji/gramux/cmd/gramux@latest
```

From a clone:

```sh
git clone https://github.com/i-Naji/gramux
cd gramux
go install ./cmd/gramux
```

By hand, take the archive for your computer from the [releases page](https://github.com/i-Naji/gramux/releases) and put `gramux` in a folder on your `PATH`. The program isn't signed yet, so macOS or Windows may warn about a copy that a browser downloaded. `gh attestation verify FILE --repo i-Naji/gramux` checks where a download comes from.

</details>

Then try it on made-up chats, without an account:

```sh
gramux demo
```

## Connect your Telegram

Follow the [first steps](docs/start.md). You get an API ID from Telegram, answer a few questions in `gramux setup --client claude` and scan a QR code or type your phone number. It ends with your agent summarizing your Saved Messages.

`gramux setup` connects Claude Code, Codex or Cursor for you. To add one later, give it its own access first. Here Codex may read your Saved Messages:

```sh
gramux access add codex --account main --chats me
gramux mcp add codex
```

`gramux mcp add manual --access NAME` prints the settings for other clients.

`gramux setup` also offers an optional [skill](docs/permissions.md#the-skill), a short guide that helps Claude Code and Codex use Telegram well.

## How it works

```text
 Claude Code, Codex, Cursor        Gramux, on your computer            Telegram
 ┌────────────────────────┐        ┌─────────────────────────┐        ┌───────────┐
 │ asks to read or send   │ ─────> │ checks what this agent  │ ─────> │ your      │
 │ has only its own token │ <───── │ may do, holds the login │ <───── │ account   │
 └────────────────────────┘        └─────────────────────────┘        └───────────┘
```

1. You sign in once, with a QR code or your phone number. Telegram then lists Gramux under Settings → Devices, as it does Telegram on another computer.
2. You give each agent an access: the chats it may read, the chats it may write to, and a token of its own. The agent never gets your Telegram login.
3. When an agent asks for messages, Gramux checks its access, fetches them from Telegram and passes them on. It refuses anything outside the access.

Your login, the accesses, your chat list and the log of what agents changed are in `~/.config/gramux/` on your computer. Protect that folder like a password. Agents on the same computer talk to Gramux directly, without a server in between.

Gramux doesn't save the chats that an agent reads. It saves research results and downloaded files for 30 days, and messages that your bots receive for 90. You can [change that](docs/operations.md#retention). See [what stays on disk](docs/operations.md#what-stays-on-disk) for the full list.

If the agent uses a cloud model, what it reads goes to the company that runs that model, like anything else you show it.

## What you control

An agent can't read or write in any chat until you allow it. Allow single chats, or allow all and block some:

| I want the agent to | I type |
|---|---|
| Read one more chat | `gramux access allow claude read user:123` |
| Read every chat except one | `gramux access block claude @boss`<br>`gramux access allow claude read all` |
| Write to a chat | `gramux access allow claude send user:123` |
| Lose its access | `gramux access revoke claude` |

`gramux access show claude` shows what it can do now. [Agents and permissions](docs/permissions.md) has the rest.

- Reading leaves messages unread.
- Sending needs its own permission. You can also have sends, edits and deletions wait until you approve them on your phone.
- Every write and every refused call is logged, without the message text.
- An agent that can list chats sees all of them, blocked ones too: names, usernames, unread counts and last activity, but no messages.

Gramux can't protect you from a program that runs as you: such a program can read the token files and change the configuration.

With a bot of your own, an agent can ask you a question on Telegram, and you can answer the permission prompts of Claude Code and Codex there. See [your own bot](docs/owner-bot.md).

## Disconnect

This removes Gramux from the client and deletes the client's access:

```sh
gramux mcp remove claude --revoke
```

To end the Telegram login too, run `gramux logout`, or end the session in Telegram under Settings → Devices.

## Documentation

- [First steps](docs/start.md)
- [Agents and permissions](docs/permissions.md): what an agent may do, clients, limits, the log
- [Your own bot](docs/owner-bot.md): approvals, questions, permission prompts, alerts
- [Tools](docs/tools.md): what agents can call
- [Accounts](docs/accounts.md): sign in, import a session, add bots
- [Remote clients](docs/remote.md): claude.ai and ChatGPT
- [Running Gramux](docs/operations.md): as a service, backups, troubleshooting
- [Development](docs/development.md)

Before 1.0, tool names and settings can still change. The [changelog](CHANGELOG.md) says what did, and [upgrading](docs/operations.md#upgrading) how to update. Please report security problems [privately](SECURITY.md).

Gramux isn't affiliated with Telegram.

## License

[MIT](LICENSE)
