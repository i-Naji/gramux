# Your own bot

[Gramux](../README.md)

A bot that belongs to you can ask for approval before an agent writes, bring you an agent's questions and results, forward permission prompts and send alerts. [Pair one first](start.md#optional-pair-your-own-bot).

`owner_bot` in the configuration names the bot that asks you, and `approvals.bot` the one for approvals. If you set one of them, it does both jobs. With several tenants, each has its own: `"owner_bot": {"home": "mybot", "work": "workbot"}`.

Agents can read your chat with the bot if you allow it. They can't write there or act as the bot.

## Approve writes

You can require approval before an agent sends, edits or deletes a message. The bot sends you a card, and nothing happens until you tap **✅ Approve** or **❌ Deny**.

This command replaces the whole access. Look at `gramux access show claude` first and add what you want to keep, such as blocks or `--allow-owner`:

```sh
gramux access add claude --account main --profile reply --chats me,user:123 --send-to me,user:123 \
  --approve send,edit --approve-chats user:123 --approval-bot mybot --replace-access
```

`--approve` says which writes wait:

| Word | Holds |
|---|---|
| `send` | Text, files, albums, polls, places, contacts, dice, tables, inline results, forwards, messages to bots, sending a scheduled message now |
| `edit` | Editing, pinning, unpinning, closing a poll |
| `delete` | Deleting messages, also scheduled ones |
| `react` | Reactions and votes |
| `press` | Pressing a bot's button |
| `join` | Joining a channel, leaving a chat, deciding a bot's join requests. A research job then never joins and reports `needs_join` |
| `admin` | Every change made with the [management tools](tools.md#manage-the-account), also stickers and stories |

Use `send,edit` together. With `send` alone, an agent can edit a message after you approved it.

With `--approve-chats`, only writes in those chats wait. Changes to the whole account always wait. If a name or folder in that list can't be looked up, every chat waits.

These never wait: drafts, read marks, typing, downloads, exports, starting research, archiving, muting and messages to you.

### What the card tells you

The card names the access, the account, the action and the chat, and shows a preview. Where a request holds only numbers, it shows the chat's name and how the message reads now. Links and buttons are shown with their targets, and the words of others stand behind a bar (`│`).

Long texts are shortened, and the card says so. Approving a shortened preview authorizes the full request, including anything omitted.

For forwards and copies, the card shows who wrote each message and what it says. If Gramux can't read them, or they don't fit on a card, the agent gets an error and you aren't asked.

A card waits 10 minutes (`approvals.minutes`). Its times are those of the computer that runs Gramux. The card for a scheduled message ends a minute before it is due, and one due in less than a minute and a half is refused. Up to 20 requests of one access can wait at a time. The files that wait can be up to 6 GB, for all accesses together.

### After you decide

Gramux makes the approved write itself, once, exactly as requested. Files are copied when the agent asks, and the copy is sent. If the write would now do something else, for example because a button changed, nothing is done and the request ends as `failed: changed`. Gramux reads forwarded and deleted messages again just before acting, but an edit in the last moment can still slip through.

If you revoke or change the access before the write is made, it is not made, and the agent gets `failed` with the reason `access_ended`. A long message that was already on its way stops, and the card says `partly_sent`.

The card says done only when all of it is. Otherwise it says:

- `failed`: nothing was done
- `partly_sent` or `partly_done`: how far it got
- `uncertain`: Telegram didn't say whether it worked

After a restart, Gramux continues with what you approved. A message goes on where it stopped. Anything else that had begun is marked `uncertain` and not repeated.

The agent sees `pending_approval` with an `approval_id` and follows it with `approval_status`. The card stays in your chat with the bot.

### Without a bot

Set `"approvals": {"via": "saved_messages"}`. The card then appears in the account's Saved Messages, and you reply to it:

- To approve: `ok`, `yes`, ✅, 👍, `بله` or `باشه`
- To deny: `no`, ❌, 👎, `نه` or `خیر`

It takes up to 10 seconds. A reply written before the card ended still counts if Gramux reads it within a minute. Agents can't answer or change a card. While one waits, they can send new messages to Saved Messages and change the ones Gramux sent, and nothing else there. Writes of a bot account always need a bot card.

### In the client's window

Clients that support MCP elicitation and connect to `/mcp/session` can ask you in their own window too:

```json
"approvals": {"elicit": ["claude"]}
```

The card is still sent, and your first answer counts. List only accesses whose client you sit at: a program that accepts prompts by itself would approve everything. Remote clients can't approve this way.

## Let an agent reach you

Grant `--allow-owner`.

| Tool | Use |
|---|---|
| `ask_owner` | Get a decision: up to eight choices, or a typed reply |
| `cancel_ask` | Close an open question |
| `notify_owner` | Send you a result or an alert |
| `owner_status` | Keep one progress message up to date |
| `owner_wait` | Wait for your messages, commands and button presses |

The `ask` scope grants only the first two. Reply to the question's card itself when several are open.

For people who write agents: `ask_owner` waits up to 50 seconds per call (`wait_seconds`). On `waiting`, make the same call again with the same key. The question ends after `expires_seconds`, an hour at most. On `uncertain` it may have arrived, but an answer can't be matched to it. `buttons_only: true` ignores typed replies; without choices it only posts the text. For `owner_wait`, pass `newest_id` and `next_press` back as `after_id` and `after_press`.

## Permission prompts

When Claude Code or Codex asks whether it may do something, your bot can ask you.

| Command | What it does |
|---|---|
| `gramux hook install --client claude` | Add the hook to Claude Code, or to `codex`. Without `--client`, to both |
| `gramux hook on --for 1h` | Turn it on for an hour. Without `--for`, until you turn it off |
| `gramux hook test claude` | Send samples. Runs nothing |
| `gramux hook off` | Turn it off at once |

Open a new session afterwards. In Codex, review the command in `/hooks` and trust it.

The command or tool input goes to Telegram. Gramux withholds input that looks like a secret, that could display misleadingly or that is too long for a card, and sends a short note instead. It can miss a secret. An agent with a shell can read the hook's token or change the hook.

- For a command, tap **Allow once** or **Deny**. Typing doesn't grant anything.
- For a plan in Claude Code, tap **Approve** or **Reject**.
- For a question in Claude Code, tap a choice or reply to the card. Questions with several answers stay in the terminal.

If you don't answer within five minutes, or Gramux isn't running, the client asks in the terminal as usual. The client's other rules still apply.

`gramux hook status` shows the switch, and `gramux status` also which clients have the hook. To remove it, run `gramux hook uninstall --client claude,codex`, then `gramux access revoke hook` if nothing else uses that access. If you have several owner bots, first create the access yourself: `gramux access add hook --tenant home --account mybot --profile custom --scopes ask`.

## Alerts

Your bot can tell you about messages that matter. No agent needs to run.

```sh
gramux alert add money --account main --chats "*" --keywords invoice,payment
gramux alert add boss --account main --chats "*" --from user:123
gramux alert add pings --account main --chats chat:456,channel:789 --mentions
gramux alert list
gramux alert remove money
```

Restart Gramux after a change.

An alert fires for a new message from someone else in the chats named, if it comes from one of `--from`, contains one of `--keywords` or mentions you. Without any of these, every message in those chats counts. You get the rule, the chat, the sender, the start of the text and, for groups and channels, a link.

The bot sends at most one message every 3 seconds, with up to ten alerts in it. If it can't send, up to 200 alerts per account wait, but not through a restart. It tells you when some were lost.

Alerts need an account that receives updates, so they don't work for bots or in light mode.
