# Changelog

## Unreleased

- When Telegram ends a login, Gramux remembers why: signed out, used in two places, deleted, banned. Agents get the reason at once instead of waiting 30 seconds, `gramux status` and `gramux doctor` show it with what to do, and your owner bot tells you once. An account that uses Telegram Desktop's login or a session file in place takes up a new login by itself, without a restart.
- `gramux import --session-file` also takes the `.session` files of Telethon and Pyrogram, not only session strings.
- A session or passcode file that others can read is refused by setup, `account add` and `import`, as bot token files are. `serve` and `doctor` only warn about one that is already in use.
- Telegram's own chat (`user:777000`), where login codes arrive, is no longer part of every chat or of a folder, for accesses, alerts and webhooks. Who reads such a code can take the account over. To open it, name it itself.
- `gramux access revoke` and `access add --replace-access` fail when a running service could not be told, since the old access still works there until it restarts.
- `gramux login` sends the owner's token and your two-step password only to this computer or over https, and the token from the configuration only to that configuration's own service. A wrong two-step password is asked for again instead of ending in an error.
- `--qr --mode light` is refused: such an account could never sign in.
- `gramux login` needs no account name when only one account signs in here. `gramux account add NAME` asks how to sign in, restarts the background service and signs in. `gramux account remove` stops the background service for its work and starts it again.
- You can sign in with your phone number and the code that Telegram sends, instead of a QR code: `gramux login --phone`, `gramux account add NAME --phone`, or in `gramux setup`. The number, the code and the password are asked for at the terminal and never saved or logged.
- `gramux logout [ACCOUNT]` ends a login at Telegram, and `gramux account remove ID --sign-out` does so before it removes the account. Only logins that Gramux made itself, from this version on, are ended. If Telegram doesn't confirm it, nothing changes.
- What Gramux tells you to run fits how it runs here: `gramux service start` or `restart` where the background service is installed.
- `gramux setup` asks for the Telegram API ID and hash once and keeps them, the ID in the configuration (`api_id`) and the hash in the private file `api_hash` beside it. `gramux serve` and the background service need nothing from the terminal.
- `gramux setup` offers to run Gramux in the background, now and at every login (`gramux service install`), waits until it answers, then shows the QR code. `--service` does it without asking.
- Change one thing of an access and keep the rest: `gramux access allow`, `remove`, `block`, `unblock` and `renew`. For example `gramux access allow helper read all`, then `gramux access block helper @boss`. If a running service couldn't be told, they fail, and the same command again tells it.
- A block (`--block`, or `read_blocks` and `send_blocks` in the configuration) keeps a chat or bot out whatever else is allowed. One that can't be looked up closes its whole list.
- `gramux access list` is a table, and `gramux access show NAME` tells all of one access and whether the running service uses it.
- The cursor of a search across chats no longer names the chat where the page ended, which could be one that the agent may not read. Cursors end when Gramux restarts.
- An access can send to every chat with `--send-to-all`, or `"*"` in `send_to`. Setup asks for it, and what to block.
- `gramux service` runs Gramux through launchd, systemd or Task Scheduler. It leaves a service that it did not make alone, and brings the previous one back when an install fails or is interrupted.
- `gramux serve --log-file FILE` keeps its log to 10 MB and one older file. The service uses it on macOS and Windows.
- When `config.json` is missing but another configuration is beside it, commands name that file instead of advising setup, and setup offers it rather than beginning a second configuration. A token file that belongs to such a configuration is named as its, not one to delete.
- An agent whose service is stopped is told how to start it; one whose token the service doesn't know is told why that can be.

## 0.1.1

First public binaries for Linux, macOS and Windows, on amd64 and arm64.

- Fixed a race that could put a deleted message back at the top of a chat and report it as new in the change feed.

The binaries aren't signed. Each archive has a SHA-256 checksum and a software bill of materials.

## 0.1.0

Initial source release.

- Connect Telegram accounts by QR code, from Telegram Desktop or with a session string, and bots by token.
- Give each agent its own access: which chats it may read, where it may write, when that ends.
- Connect Claude Code, Codex and Cursor with one command, and claude.ai or ChatGPT with OAuth.
- Read, search, catch up, send, manage groups, work with bots and search public channels.
- Approve writes, answer an agent's questions and answer permission prompts on your phone, through a bot of your own.

The binaries aren't signed. The Dockerfile and the service files are examples to adapt.
