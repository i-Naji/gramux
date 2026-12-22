# Agents and permissions

[Gramux](../README.md)

## Give an agent access

Each agent has a named access with its own token. The token is in a private file under `tokens/` beside the configuration, which holds only its hash. An access reaches only what you allow.

| I want the agent to | I type |
|---|---|
| Start with one chat to read | `gramux access add helper --account main --chats user:123` |
| Read more chats | `gramux access allow helper read user:456 @name` |
| Write to a chat | `gramux access allow helper send user:123` |
| Read every chat | `gramux access allow helper read all` |
| Never reach some chats, whatever else is allowed | `gramux access block helper @boss "folder:Private"` |
| Never write to a chat it reads | `gramux access block helper send user:123` |
| Reach a blocked chat again | `gramux access unblock helper @boss` |
| Stop reading a chat, or writing to it | `gramux access remove helper read user:456` |
| Save files from the chats it reads, or stop that | `gramux access allow helper files`, `gramux access remove helper files` |
| Work 30 days longer | `gramux access renew helper 30d` |
| Lose its access | `gramux access revoke helper` |

`gramux access list` shows every access in a line, and `gramux access show helper` shows one in full, and whether the running service uses it yet.

`allow`, `remove`, `block`, `unblock` and `renew` change one thing and keep the rest, such as limits and approvals. They show the access before and after. With `--dry-run` they only show it and write nothing; `revoke` has no `--dry-run`.

A change counts at once if Gramux is running, and the last line says so. If the command couldn't reach the running service, it fails, and the old permissions still work there. Run it again, or restart Gramux. After a failed `renew`, only restart, because a second `renew` adds the time twice.

Every change first saves the old configuration as `config.json.bak-DATE-TIME`.

### Name chats

| Write | For |
|---|---|
| `user:123`, `chat:456`, `channel:789` | One chat. The agent can tell you the ID, and it never changes |
| `me` | Saved Messages of the account. For a bot account, its chat with its owner. An access that reads and sends only to `me` can write notes to you and to nobody else |
| `@name` | A public username. Gramux looks it up once an hour, so if the name changes hands, the access goes to the new holder. Prefer IDs for chats that matter |
| `"folder:Work"` | The chats that are in that Telegram folder now |
| `all` | Every chat, also later ones. Only for `allow` and `remove` |

`user:777000` is Telegram's own chat, where login codes arrive. `all` and folders leave it out. It opens only if you name it itself.

A chat you move in or out of a folder counts within a minute. If Telegram can't be asked, the last known list stays in force for up to five minutes, and then the folder stands for no chat. For folders that take in whole kinds of chats, Gramux works the list out itself. It doesn't know who is a contact, so there it counts only the people named in the folder. The agent's `access` tool lists the chats in each folder and explains any omissions. No agent can change a folder that an access uses.

### Allow and block

There are two lists for reading and two for sending: what is allowed and what is blocked.

| Allowed | Blocked | The agent reaches |
|---|---|---|
| `user:1`, `user:2` | | Those two |
| `all` | `user:1` | Every chat but `user:1` |
| `folder:Work` | `user:1` | The chats in the folder but `user:1` |
| | `user:1` | Nothing. The block is kept for later |

- **A block always wins.** `allow` refuses a blocked chat and names the `unblock` command.
- `remove` takes back only what you allowed by name. If the agent still reaches the chat through `all` or a folder, the command says so and shows how to block it.
- `remove helper read all` leaves the chats you named.
- `unblock` brings back what was allowed before.
- If Gramux can't tell what a block stands for, such as a username that is gone or a folder that takes in contacts, it could be any chat, so that list allows nothing until it can. The agent's `access` tool shows this as `blocks_all_on`. IDs never have this problem.
- A block covers a chat, not a person: what they write in a group that the agent reads is still there. An agent that may see the chat list also still sees the names of blocked chats.
- A group that Telegram turns into a supergroup gets a new ID. Use its `@name` or a folder, or block the new ID too.
- Bots have their own list, `--bots`. A block keeps a bot out as well. Research channels are `--sources`; there only a block by the channel's `@name` holds, not one by its ID.
- When you approve something in a blocked chat, the card doesn't quote its messages if the agent could read the card.

### Set all of an access at once

`access add` makes a new access. With `--replace-access` it replaces everything in an existing one: what you leave out is gone, including blocks and an expiry. `--rotate` makes a new token.

```sh
gramux access add reader --account main --chats user:123,chat:456
gramux access add helper --account main --profile reply --chats user:123 --send-to user:123
gramux access add assistant --account main --profile reply --all-chats --send-to-all --block @boss --approve send,edit
gramux access add analyst --account main --profile research --sources @channel_one,@channel_two
```

The third one asks you before it sends or edits, which needs [approvals](owner-bot.md#approve-writes) to be set up. Reactions, votes and deletions wait only if you name them too.

A scope is one permission, such as reading. A profile is a ready set of them:

| Profile | What the agent can do |
|---|---|
| read-only (default) | See the chat list and look up public chats. Read, search and wait for messages in the chats you name |
| reply | The same, and send to the recipients you name. This also covers edits, reactions, pins and votes there |
| research | Search the public channels you name and get matching posts with links |
| custom | The scopes you choose with `--scopes`, each with the lists it needs |

| Option | What it does |
|---|---|
| `--chats`, `--all-chats` | What it may read |
| `--send-to`, `--send-to-all` | Where it may write. Add `--approve send,edit` to [see each message first](owner-bot.md#approve-writes) |
| `--block`, `--block-read`, `--block-send` | Chats to block for both, for reading or for sending |

### More limits

- `--expires 24h`, `7d` or a time such as `2027-01-31T18:00:00Z` ends the access then.
- Saving files needs `--allow-files`. Joining channels needs `--allow-join`, and sending research results to Saved Messages `--allow-deliver`.
- `--allow-owner` lets the agent reach you [through your bot](owner-bot.md).
- `--approve send,edit` makes writes [wait for you](owner-bot.md#approve-writes).
- `--allow-admin` lets it [manage groups and contacts](tools.md#manage-the-account).
- No agent can sign an account in. That stays with you, through `gramux login` and `gramux account add`.

After changes to accounts or alerts, or after `gramux setup`, restart Gramux: `gramux service restart`, or stop and start `gramux serve`. When an access gets new tools, the command says that its client needs connecting again.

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

The client starts `gramux mcp`, a small program that passes messages to the service, so Gramux must be running. Clients that speak Streamable HTTP can connect directly:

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
