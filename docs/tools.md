# Tools

[Gramux](../README.md)

What agents can call. This page is for people who write agents or want to know what each permission opens. "The token" here means the [access](permissions.md) that the agent uses.

## Choose tools

A client gets the `core` set unless you ask for more, so an agent starts with a short list. Tools that the access or the account type can't use are left out.

```sh
gramux mcp add claude --tools core,watch
```

Over HTTP, write `?tools=core,watch`. Single names work too, such as `?tools=find,read,wait`.

| Set | For |
|---|---|
| `core` | Find and read chats, send, wait, download, reach you through your bot |
| `watch` | Follow changes, catch up, find people who wait for an answer |
| `media` | Look at files, send them, transcribe voice messages |
| `compose` | Polls, tables, places, drafts, scheduled messages, forwards |
| `manage` | Mark and organize chats, edit, delete, pin, react, join |
| `bots` | Talk to bots, or work as one |
| `admin` | [Manage groups, contacts and your profile](#manage-the-account) |
| `research` | Search public channels |
| `all` | Everything the access allows |

A permission alone doesn't add a tool: an agent that may read still needs the `watch` set for `catch_up`. `gramux mcp add` picks the sets that fit an access, and `--tools` overrides that. `gramux doctor --access NAME --tools core,watch` shows what an agent gets with a choice.

Some tools are in no set, such as `search_global`, `thread_read` and `chat_export`. Ask for them by name or with `--tools all`. The access must still allow them.

The `core` tools:

| Tool | Use |
|---|---|
| `access` | What this token allows: accounts, scopes, chats, bots and sources. Offered with nearly every choice |
| `chats`, `find` | List chats; find people, bots, groups and channels by name |
| `inbox` | Unread messages in the chats the token reads |
| `read` | Page through a conversation |
| `search` | Search one chat, or all the token reads |
| `wait` | Wait for messages newer than `after_id` |
| `send` | Send text or a reply |
| `download` | Save an attachment on the computer that runs Gramux |
| `usage`, `approval_status`, `audit` | Limits left; a write that waits for approval; the token's own writes and refusals |
| `ask_owner`, `cancel_ask`, `notify_owner`, `owner_status`, `owner_wait` | [Reach you through your bot](owner-bot.md#let-an-agent-reach-you) |
| `presses`, `commands_set` | For bot accounts: button presses and the command menu |

`chats` leaves out archived chats unless asked and returns 50 at a time. In light mode it knows only recent chats.

## Read less, in fewer calls

- `read`, `search` and `search_global` take `since` and `until`: a time (RFC 3339), a date, or a span back from now such as `48h` or `7d`. A `read` with a window returns up to 200 messages by default and 1000 at most, newest part first, with `window: {since, until, oldest_reached, complete}`. While `complete` is false, pass `next` as `before_id` with the same window.
- `format: "compact"` gives one line per message: `id [date] hh:mm Sender: text [media] ↩reply "preview" @me`, in UTC. A `senders` map has each name's ID and username. `text_max` cuts long texts, and `fields` keeps chosen fields in the full format. It works in `read`, `search`, `search_global`, `wait`, `wait_all`, `inbox`, `thread_read`, `saved_read`, `message_context` and `unseen_list`.
- `search` filters by `from` (`user:123` or `@name`), `media` (`photo`, `video`, `voice`, `round`, `file`, `link`, `music`, `gif`), `mentions_me` or `pinned`, one kind at a time. With a filter, `q` is optional. Only `media` works across all chats; the others need one.
- `chats` and `find` mark each chat with `access: {"read": true, "send": true}`. Without `access`, the agent can only see that the chat exists.
- Each received message has `from_id` and `from_username` beside the display name. `mentions_me` marks messages that mention the account or reply to it. `reply_preview` shows the start of a replied-to message that isn't on the page.
- Comments under a channel's post belong to its discussion group, so `thread_read` needs that group on the read list too. If it is missing, the answer names its ID.

To page, use `before_id` for older messages and `after_id` for newer ones, and keep passing `next` in the same direction while `more` is true. To wait for new messages, start from the `newest_id` of the latest page. `search` in one chat gives `next_before_id`; pass it as `before_id`. Across chats it gives `next`; pass that as `cursor`, even after an empty page.

## Follow changes

`changes` returns new, edited and deleted messages in the chats the token reads. Call it without a cursor to start watching from now, then pass back the `cursor` of each answer. With `wait_seconds`, up to 50, it waits for the next change.

- `reset` means that the cursor is no longer valid: the service restarted (`restarted`), or more than about 5000 changes went by (`overrun`). Read again what matters and go on from the new cursor.
- A `gap` means that Telegram lost updates, in the chat it names or anywhere. Read that chat again.
- Deletions in private chats and basic groups name their chat only if Gramux saw the message. The others go only to tokens that read every chat.

Accounts in light mode have no changes. You can send the same changes to a program of yours with [webhooks](operations.md#webhooks).

## Catch up

`catch_up` reads every chat the token reads that had messages since a time (`24h` by default). Private chats with unread messages come first, then chats that mention you. With `from_mark: true` it starts where the token's last catch-up ended and moves that mark.

By default it reads 20 chats with 40 messages each; `max_chats` goes up to 50 and `per_chat` to 200. `complete: false` marks a chat that has more, and `not_read` names the chats left out; with `from_mark` the next call begins with those. `partial: true` means that only recent chats of the account are known, as in light mode.

`pending_replies` lists chats where someone waits for you, read or not: a private chat whose last message is theirs, or a group whose last message mentions you or replies to you, within 7 days (`days`).

## Look at files

`view`, in the `media` set, saves a file of up to 20 MB like `download` does, and shows it to the agent:

- JPEG, PNG, WebP and GIF images up to 1 MB as an image.
- Text files up to 512 KB as text, also code, CSV, JSON and subtitles.
- For any other file, the path where it was saved.

Use `download` for larger files.

## Write

`send` and `message_edit` take `format: "markdown"` or `"html"`. Markdown covers `**bold**`, `*italic*`, `_italic_`, `__underline__`, `~~strike~~`, `||spoiler||`, `` `code` ``, fenced code, `[text](https://…)` and `>` quotes; a backslash keeps a marker as it is. HTML takes Telegram's tags: `b`, `i`, `u`, `s`, `code`, `pre`, `a href`, `blockquote`, `tg-spoiler` and `br`. Any other tag is refused.

A `send` that is too long for one message goes out in up to 10 parts, cut between paragraphs, lines or words. The receipt lists them in `message_ids`. An edit can't be split. `format_preview` shows the result without sending.

`message_forward` with `copy: true` sends without "forwarded from". `send` with `send_as: "channel:123"` posts as one of your channels, where the group allows it.

### Keys and retries

Tools that send take an `idempotency_key`. While Gramux remembers a key, it makes that request only once, so after a lost answer an agent can safely ask again. The access, the account and the arguments must be the same; with other arguments the key is refused. Gramux remembers a key for 30 days by default. After that, the same key sends a second copy. Use a new key for a new message, and only then.

Some tools have no key, such as drafts and most of the management tools. Before repeating one of those, look whether the first try worked.

| State or code | What to do |
|---|---|
| `uncertain` | Telegram didn't say whether it worked. Repeat with the same key, or look in the chat. Never use a new key. For a button press, the same key only tells the outcome |
| `partly_sent` | Only the first parts of a long text went out. The same key sends the rest |
| `pending_approval` | You were asked. Follow it with `approval_status`; don't send again |
| `flood_wait`, `cap_reached` | Wait `retry_after_seconds` |
| `stopping` | The service is stopping and did nothing. Repeat in a minute |
| `forbidden` | The access doesn't allow it |

Errors name a `field` or an `action` where that helps. At `/mcp`, a read ends when its connection does, and a write goes on. At `/mcp/session`, cancel the call to end it.

## Manage the account

These tools need `--allow-admin` and the `admin` set. This example has every change and every message wait for [your approval](owner-bot.md#approve-writes):

```sh
gramux access add manager --account main --profile reply --chats chat:456 --send-to chat:456,user:123 --allow-admin --approve admin,send,edit
gramux mcp add codex --name telegram-manager --access manager --tools core,admin
```

| Tool | Operations |
|---|---|
| `contacts_manage` | add (by `user` or `phone`), delete, block, unblock, blocked |
| `folders_manage` | list, create, edit, delete |
| `chat_manage` | create (group, supergroup, channel, forum), edit, members, invite_create, invites, invite_revoke, join_requests, join_approve, join_decline, ban, unban, kick, promote, demote, slow_mode, admin_log |
| `topic_manage` | create, edit, close or reopen a forum topic |
| `profile_manage` | set (name, bio), privacy, privacy_set, sessions, session_end (any but the one Gramux uses) |
| `extras_manage` | stories, story_post, stickers, sticker_send, stars, gifts, boosts |

Group and channel operations work only in chats on the send list, and people added to a new group must be on it too. `promote` makes a moderator, never an admin who can add admins. `privacy_set` sets who a rule applies to (`value`) and adds or clears exceptions. Rules you don't name stay as they are. A sticker or a story counts as a message.

When Telegram gives no answer, Gramux doesn't repeat the change, because the first try may have worked. It answers `uncertain`, or `unavailable` when adding a contact. Look before asking again: a second request can make a second group.

An operation of two steps can stop after the first. It then answers `partly_done`, with `steps_done` and a `note` on what is left. A kick is a ban followed by an unban, so after `partly_done` the person may still be banned. Look at the members before you use `unban`.

`channel_join` sends one request. If it stays `uncertain`, or the admins never answer, `again: true` asks once more. `gramux join reset CHANNEL --account ID` makes Gramux forget the first request, so that the agent may ask again.

## Research

`research_start` searches the public channels on the access's source list. Pass the ID it returns to `research_status` and `research_result`, which gives matching posts, links and what was covered. The agent writes the summary.

## Resources and prompts

Clients with MCP resources can attach these without a tool call:

- `telegram://access`
- `telegram://ACCOUNT/chats`: the newest 100 chats
- `telegram://ACCOUNT/chat/CHAT/recent`: the newest 50 messages of a chat; CHAT is an ID, `me` or `@name`

Clients with MCP prompts can offer `digest` (chat, since, language), `catch_up` (since), `reply_drafts` (chat, tone; never sends) and `research_brief` (topic, sources).
