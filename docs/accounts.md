# Telegram accounts

[Gramux](../README.md)

## Use an existing configuration

Set `GRAMUX_CONFIG` to the file's absolute path in both terminals and run `gramux setup`. Choose an existing account, the allowed chats and a client. Review the preview before confirming. Restart the service to pick up the change.

## Sign in

The [first steps](start.md) show a first login with a QR code. `gramux setup` asks for the API ID and hash once and keeps them.

For a separate installation, keep the database and tokens in their own directory. Set the same config path in every terminal that manages that installation.

```sh
export GRAMUX_CONFIG="$HOME/.config/gramux/live/config.json"
gramux setup --live
```

For a new QR login, start Gramux when prompted and scan the code from **Settings → Devices → Link Desktop Device** in Telegram. Later, with Gramux running, `gramux login` does the same. If several accounts sign in here, name one: `gramux login main`. You can end this session in Telegram's device list.

### With your phone number

No second device to scan with? Choose **Phone number** in `gramux setup`, or run:

```sh
gramux login main --phone
```

Type the number with its country code, then the code that Telegram sends you, and your two-step password if you have one. The code comes to your Telegram app if you use one, else by SMS or a call. Press Enter without a code to have it sent again. Codes run out, and Telegram gives few of them, so use the QR code if you can.

- It needs a terminal. Gramux does not take the number, the code or the password as an option, and does not save or log them.
- Type the code only into your own terminal. Never give it to an agent or anyone else.
- It does not make new Telegram accounts, and does not take codes sent by email. Use the QR code there.

### With an existing session

To reuse an existing session, choose the Telegram Desktop data folder or a session string file. For Desktop, choose the account index starting at zero and supply a passcode file if needed. Gramux reads the source without modifying it. Keep the original client disconnected while using that authorization.

## Scripted setup

For scripted setup, choose **one** of the following commands. Replace the example chat ID and paths with your own.

```sh
gramux setup --non-interactive --live --account main --qr --chats user:123456
gramux setup --non-interactive --live --account desk --tdata ~/Library/Application\ Support/Telegram\ Desktop/tdata --tdata-account 0 --chats user:123456
gramux setup --non-interactive --live --account work --session-file ~/private/work.session --chats user:123456
```

## Import an existing session

There are two ways to use a login that another app made:

| | Use it in place | Import it (copy) |
|---|---|---|
| Command | `gramux account add work --tdata FOLDER` or `--session-file FILE` | `gramux import --account main --tdata FOLDER` or `--session-file FILE` |
| Gramux | reads the original at each connection and never changes it | keeps a copy of its own |
| If you delete the original | stops working | goes on working |
| Before | nothing | the account is in Gramux, and Gramux is stopped |

| You have | In place | Import |
|---|---|---|
| Telegram Desktop's `tdata` folder, with or without a passcode | yes | yes |
| Session string of Telethon, Pyrogram, GramJS or gogram, in a file | yes | yes |
| `.session` file of Telethon or Pyrogram | no: its app writes to it | yes |

Whoever has such a file has the whole Telegram account, so Gramux refuses a session or passcode file that others can read (`chmod 600 FILE`). It only warns about one that an account already uses.

An external session and an imported copy both reuse an existing authorization. Avoid running two clients with that authorization at once. QR login creates a separate authorization. To import a copy, stop the service first and choose one source for a managed account.

```sh
gramux import --account main --session-file /private/session.txt
gramux import --account main --tdata /path/to/tdata --tdata-account 0
```

Import writes a local session plus an adjacent `.imported` marker. Keep them together. Replacing an existing session needs `--force`, which also [clears what the account left](#give-an-account-to-another-telegram-user). Pass `--tenant` if the same account ID exists in several tenants.

## Give an account to another Telegram user

Gramux remembers which Telegram user first signed in to each account. Approvals, research jobs and caches go by the account's name, so a session, login or bot token of someone else is refused with `other_user`, and the session that was there stays. A login that is refused is signed out again.

Stop Gramux before switching an account to a different Telegram user. Then it depends on how the new user signs in:

- **Imported session.** Supply the source even if an earlier import was refused.

  ```sh
  gramux import --force --account main --session-file /private/session.txt
  ```

- **QR login or a new bot token.** Omit the source. Gramux sets the saved session aside.

  ```sh
  gramux import --force --account main
  ```

  Then start Gramux and run `gramux login main`. For a bot, put the new token in its `bot_token_file` first and pair it afterwards.

Either one:

- **clears** the account's pending approvals, its research jobs and results, its chat list and other caches, and a bot's pairing with its owner. The output says how much. If the account never connected, Gramux does not know who it was. What is kept by Telegram user, such as the chat list, then stays, and the output says so; the new user does not see it.
- **sets the old session aside** as `ACCOUNT.session.old-DATE-TIME` beside it, readable only by you. Its authorization stays open at Telegram. If nobody needs it, end it in Telegram under Settings, Devices, and delete the file. To go back, stop the service, run the command again, and rename the file to `ACCOUNT.session`, with its `.imported` file if it has one.
- **keeps** the journal of sends, the audit log, and the files in `FILES/TENANT/ACCOUNT`. Downloads and exports of the old user can no longer be sent by an agent. What you put into `owner/` can, also as the new user, so move it away if it should not.

The clearing comes before the new session is written, so if the command is cut off, run it again.

## When a login ends

Telegram can end a login at any time. Gramux then remembers why, answers agents at once, shows it in `gramux status` and `gramux doctor`, and tells you once through your [owner bot](owner-bot.md) if you have one.

| What happened | What to do |
|---|---|
| Signed out, ended from another device, or expired | Sign in again (below) |
| The same login was used in two places at once | Sign in again. Closing the other app is not enough: Telegram has ended the login for both. A QR login of its own avoids it |
| The account was deleted | Signing in again doesn't help. `gramux account remove ID` |
| Telegram banned the account | Open Telegram's own app to see how to appeal |

How to sign in again depends on where the login came from:

| Login | How |
|---|---|
| QR code or phone number | `gramux login ID`, or `gramux login ID --phone` |
| Telegram Desktop's `tdata`, used in place | Sign in again in Telegram Desktop |
| Session string file, used in place | Put a new session string in the file |
| Imported copy | Stop Gramux, then `gramux import --force --account ID` with the new session |

The two used in place need no restart: Gramux sees the new login at the next call. Without a new one it tries the old login again once an hour. Telegram often says only that a login is no longer valid, not why; Gramux then says just that.

## Connection modes

Sessions used in place and imported ones default to light mode, and QR logins to normal. Override this per account with `"mode":"normal"` or `"mode":"light"`. Finish QR login in normal mode before switching it to light.

- **Normal mode** follows updates while connected. It connects on demand and disconnects after 20 idle minutes by default. Set `"connection":{"idle_minutes":0}` to stay connected.
- **Light mode** skips update synchronization:
  - The chat list covers recent dialogs and may be partial.
  - Waits poll on demand at intervals of one, two and four seconds, then every five.
  - The account-wide `wait_all` needs normal mode.
  - A light connection normally lasts up to five minutes after the last MCP call, with a 20-second grace period after an explicit session close.

## Add an account

```sh
gramux account add work
```

It asks how to sign in. If Gramux runs in the background, it then restarts it and signs you in. To answer in the command, add `--qr`, `--phone`, `--tdata FOLDER`, `--session-file FILE` or `--bot-token-file FILE`. Without a terminal, or if `gramux serve` runs in one, it says what to do next.

`gramux account list` shows IDs, how each account is authorized, its mode and which tokens can use it. It never shows session material. A new account is usable by no agent until you grant access to it.

## Remove an account

Preview the paths and accesses that will change, then remove it. The background service is stopped for this and started again. A `gramux serve` in a terminal you stop yourself.

```sh
gramux account remove work --dry-run
gramux account remove work
```

Answer yes to proceed. For a script, add `--yes`. If several tenants use the ID, specify `--tenant T`. Keep at least one account. First change any `owner_bot`, `approvals.bot`, alert or webhook that uses this account.

Gramux ends pending approvals and clears the account's jobs, bot pairing and caches. A chat list stays if another account uses the same Telegram user. If the user was never recorded, Gramux cannot identify the chat list to clear it. It deletes managed downloads, staged approval copies, the session and its `.imported` marker. It removes the account from accesses and revokes accesses left without an account, deleting their token files. For a bot, Gramux drops matching `@ID` entries from this tenant's `bots` lists. Check those lists yourself if the bot's Telegram username differs from its account ID. An access left without a scope is revoked. Removing the last access offered through OAuth disables OAuth.

The command saves a backup of the configuration and writes the new configuration last. If interrupted, repeat the command. The audit log and journal of sends follow their retention rules. Files in `owner/`, `.old-` session copies, bot token files and authorizations used in place (`tdata` or `string_file`) stay where they are.

**The login stays open at Telegram**, unless you add `--sign-out`. Gramux then signs the account out first, and removes nothing if Telegram doesn't confirm it. This needs the background service. Otherwise end the login under Settings, Devices. A bot's login ends when you revoke its token with @BotFather.

## Sign out

```sh
gramux logout work
```

This ends the login at Telegram and keeps the account, its accesses and its data here. `gramux login work` signs in again. Gramux has to run for it.

Gramux only signs out a login that it made itself. A login from Telegram Desktop, a session string or an import also belongs to the app it came from, so end that one in Telegram under Settings, Devices. The same goes for logins made by a Gramux that had no `gramux logout` yet, because it kept no note of them.

## Add a bot account

[Create a bot, save the token and pair it](start.md#optional-pair-your-own-bot). For a bot that agents operate directly, omit the `--owner-bot` assignment. Give it a separate token from the bot that handles approvals.

`gramux account add mybot --bot-token-file /path/to/private.token` also accepts `--allow-users user:123,user:456`. Use a file with mode 600. Bots stay connected and always use normal mode.

Run `gramux login mybot`. Open the private link and press **Start**. The first person to use the link becomes the owner. It expires after ten minutes. To change the owner, run `gramux login mybot --repair`.

How it works:

- **One receiver per token.** Exactly one Gramux process on a host receives a bot's updates; a second one is refused with the path of the lock it found. Other programs using the same token (another bot framework, for example) can't be detected, so give Gramux its own bot.
- **Owner and allowed users.** Only the paired owner and the people in `allow_users` can use the bot.
- **Status.** `gramux status` and `gramux doctor` use the running service's bot connection and pairing reports when a local owner token is available.

**Reading.** Bots can't fetch history or search, so Gramux keeps messages it receives, including updates Telegram still supplies after a disconnect, and serves `read`, `chats` and `wait` from that store:

- `chats` lists the chats the bot has received messages in.
- `read` pages through what was kept. Each page carries `kept: {since, note}`, so an agent can tell what the bot couldn't see.
- On a bot account, `me` is the owner's private chat with the bot. `--chats me` gives an agent exactly that conversation.
- Private messages from anyone other than the owner and `allow_users` are ignored and never kept. Group messages are kept, but a bot in a group only receives commands and mentions unless BotFather's privacy mode is off for it.
- Messages are kept for `retention.bot_messages_days` (default 90 days). An `update_gap` event means messages may be missing.

**Writing.** A bot account sends, edits, deletes and reacts as the bot, through the same journal, idempotency keys and audit log as your own account. This is for bots that agents work as. The bot in `owner_bot` or `approvals.bot` asks you for your approval, so no agent can write as it: there, agents use `notify_owner` and `ask_owner`.

- `send` takes `buttons`: rows of `{text, data}`, where the data comes back when someone presses the button, or `{text, url}`. `message_edit` replaces them; Telegram drops buttons an edit leaves out, so give them again to keep them.
- `presses` lists who pressed which button in a chat, oldest first, and waits for new presses. Gramux answers every press at once so the button stops spinning; the agent replies by sending or editing a message. Presses from anyone other than the owner and `allow_users` are answered "Not allowed" and not kept.
- `commands_set` replaces the bot's command menu. Commands arrive as messages such as `/digest`.
- `file_send` and `poll_send` send files, photos, voice notes and polls as the bot. The bot uploads the file itself.
- `bot_events` brings what isn't a message:
  - inline queries from people allowed to drive the bot, typed as `@your_bot query` in any chat. An access gets those of the people on its read list, such as `--chats user:123`, and can answer only those. Turn inline mode on with @BotFather's /setinline, and answer within about 15 seconds with `inline_answer`, using up to 20 articles, each a title, a description and the text sent when chosen.
  - people joining, leaving or changing role in its groups.
  - requests to join groups it administers. Decide those with `join_decide`.
- A bot can only write to people who have messaged it first, and it can't schedule messages.
- `access` gives the bot's `link`. Add `?start=VALUE` for a deep link: the bot receives `/start VALUE`.

A bot-only token can also offer `format_preview`, `audit`, `usage`, `approval_status` and the [owner tools](owner-bot.md#let-an-agent-reach-you). The actual list depends on the token's scopes and selected tool sets. Use `--tools core,bots,compose,manage` to request the groups above.
