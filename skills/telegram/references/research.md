# Channel research

Use the research tools when the user wants to compare posts from specific Telegram channels over a time window. For a quick lookup in an existing conversation, use `search`.

1. Call `research_start` with the authorized `sources`, an inclusive `start` and exclusive `end` in RFC 3339 with a timezone, and an `idempotency_key`. Any supplied term can match. Omitting `terms` selects every post in the window.
2. Take the returned **`id`** and pass it as **`job_id`** to subsequent calls. Check `research_status` at intervals. Respect `next_run` and the job deadline. Stop polling when `result_ready` is true or `finished` is set.
3. When a result is ready, fetch `research_result` even if delivery failed. Summarize the findings and link each claim to its post when a link is available. Identify conflicting evidence. Name any channels or dates with partial or missing coverage. An unread source cannot establish that no matches exist.
4. A job that `failed` because its access was revoked or changed does not go on. Start it again if the user still wants it; the same `idempotency_key` works.
5. Use `research_cancel` only when the user asks to stop. It cannot undo earlier joins or messages.

A source can be missing with the reason `join_uncertain`, and `channel_join` can answer `uncertain`: a request to join had no answer, and Telegram does not say whether one waits. Nothing repeats it. Ask the user to look in Telegram, and call `channel_join` with `again: true` only if they say so.

Keep `join` false and `deliver_to` set to `none` unless the user specifically requests those actions. Joining makes the account visible to channel admins. Delivery to `saved_messages` sends the service's result to the user's Telegram account.
