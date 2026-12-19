# Agents and permissions

[Gramux](../README.md)

## Give an agent access

Each agent has a named access with its own token. The token is in a private file under `tokens/` beside the configuration, which holds only its hash.

```sh
gramux access add reader --account main --chats user:123,chat:456
gramux access add helper --account main --profile reply --chats user:123 --send-to user:123
gramux access add analyst --account main --profile research --sources @channel_one,@channel_two
gramux access list
```

| Profile | What the agent can do |
|---|---|
| read-only (default) | See the chat list and look up public chats. Read, search and wait for messages in the chats you name |
| reply | The same, and send to the recipients you name. This also covers edits, reactions, pins and votes there |
| research | Search the public channels you name and get matching posts with links |
| custom | The scopes you choose with `--scopes`, each with the lists it needs |

### Name chats

`--chats` says what the agent may read, `--send-to` where it may write. Both take:

| Write | For |
|---|---|
| `user:123`, `chat:456`, `channel:789` | One chat. The agent can tell you the ID, and it never changes |
| `me` | Saved Messages of the account. For a bot account, its chat with its owner. `--profile reply --chats me --send-to me` lets an agent write notes to you and to nobody else |
| `@name` | A public username. Gramux looks it up once an hour, so if the name changes hands, the access goes to the new holder. Prefer IDs for chats that matter |
| `folder:Work` | The chats that are in that Telegram folder now |

### Everything except some chats

Name chats and the agent reaches only those. Or start from every chat, also later ones, and name the exceptions:

```sh
# Nothing except these
gramux access add helper --account main --profile reply --chats user:123,folder:Work --send-to user:123
# Everything except these
gramux access add helper --account main --profile reply --all-chats --send-to-all --except user:777000,@boss,folder:Private
```

| Option | What it does |
|---|---|
| `--all-chats` | Read every chat |
| `--send-to-all` | Send to every chat and person. Add `--approve send` to [see each message first](owner-bot.md#approve-writes) |
| `--except` | Chats it may neither read nor send to |
| `--read-except`, `--send-except` | Chats it may only not read, or only not send to |

An exception always wins, also over a chat you name or a folder that holds it. Exceptions take the same names as above.

- If Gramux can't tell what an exception stands for, such as a username that is gone or a folder that takes in contacts, it can't rule out any chat, so that list allows nothing until it can. The agent's `access` tool shows this as `blocks_all_on`. IDs never have this problem.
- `user:777000` is Telegram's own chat, where login codes arrive. Keep it out when an agent may read every chat; `gramux setup` suggests it.
- An exception covers a chat, not a person: what they write in a group that the agent reads is still there. An agent that may see the chat list also still sees the names of excepted chats.
- A group that Telegram turns into a supergroup gets a new ID. Use its `@name` or a folder, or add the new ID.
- Bots are a separate list, `--bots`, that exceptions don't change. So are research channels, `--sources`, but there an exception by the channel's `@name` holds too; one by its ID doesn't.
- When you approve something in an excepted chat, the card doesn't quote its messages if the agent could read the card.

A chat you move in or out of a folder counts within a minute. If Telegram can't be asked, the last known list stays in force for up to five minutes, and then the folder stands for no chat. For folders that take in whole kinds of chats, Gramux works the list out itself. It doesn't know who is a contact, so there it counts only the people named in the folder. The agent's `access` tool lists the chats in each folder and explains any omissions. No agent can change a folder that an access uses.

### More limits

- `--expires 24h`, `7d` or a time such as `2027-01-31T18:00:00Z` ends the access then.
- Saving files needs `--allow-files`. Joining channels needs `--allow-join`, and sending research results to Saved Messages `--allow-deliver`.
- `--allow-owner` lets the agent reach you [through your bot](owner-bot.md).
- `--approve send,edit` makes writes [wait for you](owner-bot.md#approve-writes).
- `--allow-admin` lets it [manage groups and contacts](tools.md#manage-the-account).
- No agent can sign an account in. That stays with you, through `gramux login` and `gramux account add`.

### Change or end an access

To add or take away one thing, and keep the rest as it is, including an expiry and approvals:

```sh
gramux access grant helper --chats user:456 --send-to me --allow-files
gramux access ungrant helper --chats user:123 --files
gramux access grant helper --all-chats --except user:777000
```

If the agent may read every chat or a folder, `ungrant --chats user:123` makes that chat an exception, and `grant --chats user:123` ends the exception.

Each prints the access before and after, fails if a running service couldn't be told, so that you can repeat it, and says when the agent's client needs connecting again to see new tools.

To set all of an access at once, repeat `access add` with all the permissions you want and `--replace-access`. What you leave out is gone, including an expiry. `--rotate` makes a new token. Every change first saves the old configuration as `config.json.bak-DATE-TIME`.

```sh
gramux access revoke helper
```

Both commands tell a running service and say whether the change takes effect now. After changes to accounts or alerts, or after `gramux setup`, restart `gramux serve`.

An access belongs to one tenant, a group of accounts; unless you made others, there is only `home`. If it covers several accounts, the agent must name one in each call.

## Connect a client

Setup does this for the client you choose. To add another:

| Command | What it does |
|---|---|
| `gramux mcp add codex --access reader --dry-run` | Show what would change |
| `gramux mcp add codex --access reader` | Connect Codex |
| `gramux mcp remove codex --access reader` | Disconnect it. Add `--revoke` to delete the access too |

The clients are `codex`, `claude` and `cursor`. `gramux mcp add manual --access reader` prints the settings for any other. Without `--access`, Gramux uses the access named after the client.

Codex and Claude Code are changed through their own commands, and Cursor through `~/.cursor/mcp.json`, which is backed up first. If the client already has a `telegram` server that Gramux didn't add, choose another `--name` or pass `--replace`. If you move the `gramux` program, run `mcp add` again.

The client starts `gramux mcp`, a small program that passes messages to the service, so `gramux serve` must be running. Clients that speak Streamable HTTP can connect directly:

- Endpoint: `http://127.0.0.1:8787/mcp`
- Header: `Authorization: Bearer TOKEN`, with the token from its file
- Optional: `?tools=core,bots&account=main` to choose [tools](tools.md#choose-tools) and the account

Clients on other computers connect [with OAuth](remote.md).

## The skill

The skill is a short guide that teaches the agent to find chats, wait for approvals and say when a result is incomplete. It is optional.

| Command | What it does |
|---|---|
| `gramux skill install --client claude` | Into `~/.claude/skills/telegram` |
| `gramux skill install --client codex` | Into `~/.agents/skills/telegram` |
| `gramux skill uninstall --client claude` | Remove it |

`--dir` installs it elsewhere, such as `~/.codex/skills` for older Codex versions. After an upgrade, install it again. Files you edited stay as they are unless you pass `--force`.

## Limits on writes

Each user account has these limits. Telegram can impose its own on top.

| Limit | Default |
|---|---|
| `messages_per_hour` | 60 |
| `messages_per_day` | 300 |
| `new_recipients_per_day` | 20 people the account hasn't written to through Gramux in the last 30 days |
| `deletes_per_day` | 100 messages |

A file, an album, a poll or a long text sent in parts counts as one message. An approved write counts when it is made. Bots have no limits unless you set them.

Change them in the configuration, at the top for every user account or on one account to replace them there. `{}` removes the limits. `jitter_seconds`, up to 60, adds a random pause before each message:

```json
"caps": {"messages_per_hour": 30, "messages_per_day": 200, "new_recipients_per_day": 5, "deletes_per_day": 50, "jitter_seconds": 3}
```

An access can have its own limits as well, counted over all its accounts:

```sh
gramux access add helper --account main --profile reply --chats me --send-to me --max-per-hour 10 --replace-access
```

At a limit, the agent gets `cap_reached` with the time until it may go on. The `usage` tool shows what is left.

## The log

Every write and every refused call is recorded, without the message text. `gramux audit` shows them, and [the operations guide](operations.md#audit-log) lists its options. An agent can look up its own entries with the `audit` tool, but never those of another.
