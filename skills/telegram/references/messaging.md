# Messaging

## Identify the chat

- Run `find` with a name, or `username_resolve` for a public `@username`. `chats` lists the user's own chats with `kind` and `unread` filters.
- Ids look like `user:N`, `chat:N` and `channel:N`, and they belong to the account. Don't reuse an id across accounts.
- Use a public `@username` where a chat alias is accepted. Prefer a verified ID because handles can change hands.
- `me` is the user's own Saved Messages on the account in use. On a bot account (`access` shows `kind: bot`), `me` is the owner's chat with the bot, and reads show only what the bot received since `kept.since`. Use it when they say "send it to me" or "save this". The token must list `me` (or that account's own id) to read or send there.
- Check the chat's `access` flags for read and send permissions. A match in `find` alone grants neither.

## Read without side effects

- `read`, `inbox`, `search`, `search_global` and `wait` leave unread counts unchanged.
- Each message carries its author, date, reply target and a description of any media. Mention the media, but don't download it unless the user asks.
- Pagination: `before_id` goes back, `after_id` goes forward. Forward pages start right after the cursor and arrive oldest first. Keep following `next` in the same direction while `more` is true.
- Time windows: `read`, `search` and `search_global` take `since` and `until` (`48h`, `7d`, `2026-12-13`, RFC 3339). A windowed `read` returns up to 200 messages by default (`limit` up to 1000), newest part first, with `window: {since, until, oldest_reached, complete}`.
- `reply_preview` gives the start of a replied-to message that isn't on the page, so you don't need an extra read.
- For `search` within one chat, pass `next_before_id` as `before_id`. In a global search, pass `next` as `cursor` even if the previous page was empty. Stop when the cursor ends or repeats, or you have enough evidence.

## Reply only when authorized

- Sending works only to recipients on the token's send list (`*` is every chat) that are not in `send_blocks`, and `send` returns `forbidden` for any other chat. Check that the chat is allowed before you draft a long reply.
- Use `reply_to` with a message id to answer a specific message.
- Resolve uncertainty about the recipient or intent before sending. If asked for a draft, show it in the conversation.
- Keep a stable `idempotency_key` for the intended message, such as `reply-2026-12-14-alice-1`. Don't put private text in the key.
- For structure, send with `format: "markdown"` (`**bold**`, `_italic_`, `` `code` ``, `[text](https://…)`, `>` quotes, fenced code). Texts longer than one message are split into parts automatically, under one idempotency key. `format_preview` shows the result without sending.

## Files

- `download` saves an attachment on the machine where the Gramux service runs and returns the path, and a `send_path` for `file_send`. Files the user put there for you are under `owner/`. It needs the files permission and a readable chat.
- `inline: true` also returns a small image you can look at. Use it only when the user wants the picture described.

## Errors

- `forbidden`: outside the token's access. Say so and don't retry.
- `not_found`: the id or message doesn't exist for this account, or the message is not in the chat you named.
- `flood_wait` with `retry_after_seconds`: Telegram asked for a pause. Respect it.
- `key_reused`: the same `idempotency_key` was used with different arguments. Use a new key for a new action.
- `too_many_waiting`: too many of your requests, or too many files, wait for the owner's approval. Nothing was sent. Wait until some are decided.
- `account_not_connected`: the account isn't logged in or connected. The owner has to run `gramux login`, or start or restart the service. Tell the user. You can't fix it with tools.
- `partly_sent`: a long message stopped in the middle, for example because Telegram asked to wait. The error counts the messages that went out. If the error has an `action`, follow it: wait `retry_after_seconds` if it is given, then make the same request with the same `idempotency_key`, which sends only the rest. Without an `action`, tell the user what went out. Never send the text under a new key.
- `other_user`: someone else's Telegram login is under this account's name. Only the owner can settle that. Tell the user.
- `invalid_request`: check the `field` the error names and fix the arguments.

## Monitoring and approvals

- Use `wait` with the last `newest_id` as `after_id`. For `changes`, start without a cursor and pass back each returned cursor. After a reset or gap, read affected chats again.
- `pending_replies` finds likely unanswered conversations. `catch_up` with `from_mark: true` advances the saved position. Report `not_read` and partial coverage.
- Use `draft_save` only if asked to save a Telegram draft. It can replace an existing draft.
- Use `view` for an authorized image or text file. It saves the attachment on the service host.
- `approval_status` may return `pending`, `approved` or `carrying_out` before the result. Only `done` confirms completion. Stop on `denied` or `expired`. For `failed`, check the reason. If the source changed, review it again. If access ended, tell the user.
- For `partly_done`, check `steps_done` and `note` before considering the remaining steps. A failed kick can leave someone banned. For `partly_sent`, an identical retry with the same key can require another approval.
- On `cap_reached`, check `usage` and respect `retry_after_seconds`.
