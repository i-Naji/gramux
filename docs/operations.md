# Running Gramux

[Gramux](../README.md)

- [Status, doctor and troubleshooting](#status-doctor-and-troubleshooting)
- [Running as a service](#running-as-a-service)
- [Upgrading](#upgrading)
- [Backup and restore](#backup-and-restore)
- [Reload permissions](#reload-permissions)
- [Stop the service](#stop-the-service)
- [Manual configuration](#manual-configuration)
- [Audit log](#audit-log)
- [What stays on disk](#what-stays-on-disk)
- [Webhooks](#webhooks)
- [Metrics](#metrics)
- [Administration](#administration)

## Status, doctor and troubleshooting

| Command | What it does |
|---|---|
| `gramux status` | Accounts, access, service, ended logins, bot connections and hooks |
| `gramux health` | Exit code 0 when the running service is ready |
| `gramux doctor` | Check every step. Add `--access NAME` if you have several agents |
| `gramux doctor --login-state` | Also ask each account's login state |

`status` also shows which clients have the hook of this `gramux` and configuration, and when a timed hook ends. In Codex, check in `/hooks` that you trust it. A test card can reach Telegram even if the client has turned the hook off.

`doctor` reports `ok`, `warn`, `fail`, `unavailable`, `unauthorized` or `skipped` for each step. It reads no messages, signs in nowhere and writes nothing. Each call has a time limit, and it never follows redirects, so a token is never sent anywhere else. `--login-state` is off by default because it can connect an idle account to Telegram.

Both commands show bot connections (from `/admin/bots`) if the owner's token file is on this computer.

| Symptom | Next step |
|---|---|
| `nothing is listening`, or `Gramux is not running` from an agent | `gramux service start` if you installed the service, else run `gramux serve` with the same `--config` and keep it running |
| `no configuration at …/config.json. live.json beside it is a Gramux configuration` | Your configuration has another name. Pass `--config` with it, or set `GRAMUX_CONFIG`. `gramux setup` without it offers that file |
| `Gramux has no Telegram API ID and hash` | Run `gramux setup` once: it asks for them and keeps them, the ID in the configuration and the hash in the private file `api_hash` beside it |
| `401` and `does not know this agent's token` from an agent | The running service uses another configuration than the one that made the token, or the access was revoked. `gramux status --config FILE` for each file shows which one has it |
| `[unauthorized] mcp` right after setup, or after `access add` said that the service still uses the old permissions | `gramux service restart`, or stop and start `gramux serve` |
| `agent credential: does not hold the token` | Use the token file made for that access, or `gramux access add NAME --rotate …` |
| `account_not_connected` from a tool, or `problem` in `gramux status` | Telegram doesn't accept the account's login. The message says why and what to do; see [When a login ends](accounts.md#when-a-login-ends) |
| `other_user` from a tool or `gramux login`, or `gramux import --force` in the log | The account signed in as another Telegram user than before. Sign in as the one it was, or [give the account to the new one](accounts.md#give-an-account-to-another-telegram-user) |
| `429` at `/mcp/session` | One token has 32 sessions open. Close some, or wait: a session ends after 30 minutes without a call |
| `forbidden` from a tool | The request is outside that access. `gramux access show NAME` shows what it has. Add what it needs with `gramux access allow NAME read user:123` (or `send`, or `files`). If the agent's `access` tool shows `blocks_all_on`, a [block](permissions.md#allow-and-block) can't be looked up |
| A client lists no Telegram tools | Check that `--tools` matches the access (`gramux access show NAME` shows the default) and that serve is running |
| `a service already answers` from serve | One service is already running. Use `gramux status` |
| `in use by process N` from serve or import | That process has the database or the session file. Stop it first. The lock ends with its process, so the `.lock` file never needs deleting. Do not delete it while the service runs: a second process could then take a new one |
| `has 2 names (hard links)` from serve or import | Each name of one file would have its own lock. Keep one name, and make the others copies |

## Running as a service

`gramux service` runs Gramux in the background on macOS, Linux and Windows. `gramux setup` offers it at the end, so you usually don't type this:

```sh
gramux service install
gramux service status | start | stop | restart | uninstall
```

The API ID comes from the configuration (`api_id`) and the hash from the private file beside it (`api_hash`, or the file that `api_hash_file` names). `gramux setup` puts them there. You can also set `TELEGRAM_API_ID` and `TELEGRAM_API_HASH` in the terminal; the hash is then written to that file. The files of the service hold no secret.

`install` waits until the service answers, and says where its log is if it doesn't. It refuses to run while another `gramux serve` answers on the configured address. It never replaces or removes a service called `gramux` that it didn't make. If a new install fails or you press Ctrl-C, the previous service comes back.

- **macOS:** a LaunchAgent at `~/Library/LaunchAgents/gramux.plist`, logs in `~/Library/Logs/gramux.log`. The log keeps to 10 MB and one older file, `gramux.log.1`. It starts at login. `stop` unloads it until `start` or the next login.
- **Linux:** a `systemd --user` unit at `~/.config/systemd/user/gramux.service`. Run `loginctl enable-linger $USER` to start it before login and keep it running after logout. Logs are in `journalctl --user -u gramux`.
- **Windows:** a Task Scheduler task, `gramux`, that runs at your logon. It needs no admin rights and runs as you. The launcher `%LOCALAPPDATA%\gramux\run-gramux.cmd` sets the environment, and the log is `%LOCALAPPDATA%\gramux\gramux.log`, kept to 10 MB and one older file. What keeps gramux from starting at all is in `gramux.log.start`. The launcher starts gramux again about five seconds after it exits with an error or is killed. After ten failures in a row, each within ten minutes of its start, it stops and writes why to the log; fix the cause and run `gramux service restart`. The service does not run before you log on.

### On a server, by hand

A release archive holds `gramux`, this documentation, the files below in `deploy/`, and the licences of the dependencies in `licenses/`. The files for systemd, launchd and containers are examples for a server, where you set up the service yourself.

`checksums.txt` lists the SHA-256 of each archive. GitHub also keeps a signed record of the workflow that built it, which you can check with `gh attestation verify ARCHIVE --repo i-Naji/gramux`.

**systemd** (`deploy/gramux.service`). The unit runs as a dynamic user with `/var/lib/gramux` (`StateDirectory=gramux`) as the only place it can write, so write the paths in `config.json` under it, or leave them relative: they are relative to the configuration file. The API hash is a systemd credential (`LoadCredential`, from `/etc/gramux/api_hash`); the API id goes in `/etc/gramux/env` as `TELEGRAM_API_ID=…`. The unit sets `NoNewPrivileges`, `ProtectSystem=strict`, `MemoryMax=1G`, `TimeoutStopSec=20` and reloads on `systemctl reload gramux`, which sends SIGHUP: see [Reload permissions](#reload-permissions). The steps to install it are at the top of the file. Stop the service before you use `gramux import`.

**launchd** (`deploy/com.gramux.plist`). Edit the paths before you load it, and keep it private if it holds the API hash. Prefer `TELEGRAM_API_HASH_FILE` over putting the hash in the file.

**Container** (`Dockerfile`). The image is distroless and static, runs as user 65532 and has one volume, `/data`, with the configuration (`/data/config.json`, from `GRAMUX_CONFIG`), tokens, database, sessions and files. Inside a container the service has to listen on all addresses, so the configuration needs `"listen": "0.0.0.0:8787"` and `"allow_remote": true`; publish the port to the loopback only (`-p 127.0.0.1:8787:8787`) and put a TLS proxy in front of anything wider. The image's health check is `gramux health`, which asks the service's own `/readyz` at the address in the configuration and exits 1 when it does not answer 200. It prints one line and works in scripts too. Run it once with the same volume to create the configuration and log in: `docker run -it -v gramux:/data -e TELEGRAM_API_ID -e TELEGRAM_API_HASH gramux setup`, then change `listen` and add `allow_remote` in `/data/config.json`.

## Upgrading

1. Make a [backup](#backup-and-restore).
2. Replace the program: `brew upgrade gramux`, or run the [install command](../README.md#install) again.
3. Restart Gramux: `gramux service restart`, or stop `gramux serve` and start it again. Agents reconnect by themselves or need a new session.
4. Run `gramux doctor`.

Use new settings only after the restart. A running older version doesn't know them.

**Going back.** An older version doesn't start with settings that it doesn't know. The database is the same as in 0.1.1, and Gramux leaves a database of any other schema unchanged. To go back to 0.1.1:

1. Run `gramux service uninstall`: 0.1.1 has no background service.
2. Put the old program back, and as `config.json` a copy from before the update. Every command that changes the configuration saves the previous one as `config.json.bak-DATE-TIME`.
3. Look through its accesses. One that you revoked later works again if its token file is still somewhere, and 0.1.1 has no blocks.
4. Set `TELEGRAM_API_ID` and `TELEGRAM_API_HASH` in the terminal and run `gramux serve`.

## Backup and restore

```sh
gramux backup ~/backups/gramux-2026-12-16.db
```

This copies the database to a new file that only you can read, and checks the copy. The service can keep running: the copy holds what was saved when the backup began. The file appears only when the copy is complete. It refuses an existing destination and removes failed copies. If the command is killed in the middle, it leaves `FILE.NUMBER.partial` and perhaps its `-journal`. The next backup to that folder names them; delete both, they are no backup. On a file system without hard links or a rename that refuses to replace, such as some network shares, a file that another program makes under the same name in the last moment would be replaced. Names that the database, its lock and its journal use beside it (`DATABASE.lock`, `-wal`, `-shm` and `-journal`) are refused.

The copy holds the database only. Sessions, the configuration, `tokens/` and downloaded files are separate: copy the session files while the service is stopped, and treat them like passwords. Under systemd that is `/var/lib/gramux` (`gramux backup /var/lib/gramux/backups/NAME.db` as the service's user, or stop the unit and copy the whole folder); in the container it is the `/data` volume, whose files you can take with `docker run --rm -v gramux:/data -v "$PWD":/out busybox tar czf /out/gramux-data.tgz /data` while the container is stopped.

After a large deletion, SQLite reuses free pages. To return that space to the filesystem, make a backup, stop the service and run `gramux compact [--config FILE]`. Allow twice the database size in free space. The command rebuilds the database, truncates the write-ahead log and reports the file size before and after.

To restore a backup, with `gramux.db` as the database:

1. Stop the service.
2. Move `gramux.db`, `gramux.db-wal` and `gramux.db-shm`, if they are there, to another folder. A `-wal` file left beside a restored database would damage it.
3. Copy the backup to `gramux.db`. `gramux serve` makes it readable only by you.
4. Start the service.

What happened after the backup is gone from the database, though not from Telegram: the service no longer knows those idempotency keys, so an agent that repeats such a request makes the change again.

## Reload permissions

The service reads the accesses in its configuration file again, without a restart, when

- a command changed them: `gramux access add`, `allow`, `remove`, `block`, `unblock`, `renew` or `revoke`, `gramux mcp remove --revoke`, or `gramux hook install` when it makes an access,
- it gets `SIGHUP` (`kill -HUP PID`), where the system has signals, or
- an owner's token calls `POST /admin/reload`, without a body.

Reloading replaces all permissions at once: the `tokens` list, `oauth.accesses` and `approvals.elicit`. For every access that is gone or changed, Gramux closes the sessions, disconnects the remote clients and cancels waiting approvals and research jobs. A write that is under way finishes its current request and stops. An invalid file changes nothing; the answer or the log says why.

Everything else in the file, such as accounts, bots or caps, counts only after a restart. The answer names what changed there under `needs_restart`, and what the reload ended:

```json
{"file": "/home/me/.config/gramux/config.json", "removed": ["home/codex"], "changed_lists": ["oauth.accesses"], "remote_clients_ended": 1, "sessions_closed": 1, "approvals_ended": 0, "jobs_ended": 2, "needs_restart": ["caps"]}
```

## Stop the service

Ctrl-C or `SIGTERM` stops `gramux serve` in this order:

1. Nothing new begins: calls answer `stopping`, and `/readyz` answers 503.
2. Reads and waits end. A wait returns what it has so far.
3. Changes that had begun get up to 10 seconds to finish, with Telegram still connected, and so do approved writes, webhook posts and the messages of research jobs.
4. What is left is cut off. A send that was cut off is on record as `uncertain` or goes on at the next start: nothing is called failed that may have happened. A large file that you approved starts again at the next start.
5. Telegram connections close, after saving how far the updates were read.
6. The database closes.

A second Ctrl-C or `SIGTERM` ends the process at once. The next start then takes up what was open, as after a crash.

## Manual configuration

Setup writes ordinary configuration files, which you can still edit by hand. `gramux token` prints a new token and the hash to put in the file. `config.example.json` is a fixture configuration with an owner and a read-only agent. Replace its placeholder hashes with `gramux token` output and store each token in a private file.

| Field | Meaning |
|---|---|
| listen | Loopback address. Other hosts need `allow_remote`, and a TLS proxy in front |
| database, sessions, files | Paths, relative to the configuration file |
| engine | `fixture` or `gotd` |
| accounts | `{tenant, id}`, plus `session` (`tdata`, `tdata_account`, `passcode_file`, `string_file`) and `mode` |
| tokens | `name`, `sha256`, `tenant`, `accounts`, `scopes`, and the lists `read_chats`, `send_to` (`"*"` is every chat), `read_blocks`, `send_blocks`, `sources`, `bots` |
| connection.idle_minutes | Disconnect idle normal accounts after N minutes (default 20; 0 stays connected) |
| retention | How long jobs, approvals, messages, audit entries, actions and files are kept: see [Retention](#retention) |
| max_file_mb | A cap on downloads |
| research_workers | How many research jobs run at once, one for each account: 1 to 8. Not set, 2 |
| metrics_listen | A loopback `host:port` that serves `/metrics` (Prometheus text). Not set, there are none. A non-loopback address is refused |

The default configuration path is `$GRAMUX_CONFIG`, then `$XDG_CONFIG_HOME/gramux/config.json`, then `~/.config/gramux/config.json`, on every platform.

### Retention

Once an hour, the service deletes what is over for long enough. All fields are optional; these are the defaults, in days. `0` keeps for ever.

```json
"retention": {
  "jobs_days": 30, "approvals_days": 90, "oauth_requests_days": 1,
  "bot_events_days": 90, "bot_messages_days": 90, "audit_days": 90, "actions_days": 30,
  "files_days": 30, "files_mb": 5120
}
```

- `jobs_days` counts from the end of a job. `actions_days` is how long an idempotency key is remembered after its action is over. `bot_events_days` covers button presses too.
- `files_days` and `files_mb` (for each account) are about files in `managed/` only. `0` for `files_mb` is no limit.
- A write whose outcome is unknown, or that was sent in part, is kept whatever this says, so that its key never sends a second copy. `gramux action list` shows these. Look in Telegram first; then `gramux action forget ID` removes one, and its key can send again.

## Audit log

Gramux records every write an agent makes through it and every call it refuses. Writes include sends, edits, deletes, reactions, pins, polls, joins, marking chats read, organizing chats, downloads, exports, bot presses and research jobs. Each entry has the time, access name, account, action, chat, outcome (`done`, `uncertain`, `forbidden`, `flood_wait` and so on), the ids of messages sent and the hash of the request. Message text is never stored. Ordinary reads aren't audited, but a refused read is.

| Command | What it does |
|---|---|
| `gramux audit` | The last 7 days, newest first |
| `gramux audit --access codex --since 30d` | One access, the last 30 days |
| `gramux audit --denied` | Only refusals |
| `gramux audit --json` | One JSON object per line |

Agents see only their own entries, through the `audit` tool.

## What stays on disk

The SQLite database and its write-ahead log contain private account data. Secure the database, its sidecar files and its backups alike. Use `gramux backup FILE` for a consistent copy. Copying the file while the service runs can miss what is still in the log. Do not remove the WAL by hand. The `.lock` files beside the database and the sessions name the process that holds them and contain nothing else.

| Tables | Contents |
|---|---|
| catch_up_mark, catch_up_left | Where each access's last catch-up ended, and the chats it left out |
| chat, chat_sync, chat_load, chat_load_state | Chat names, usernames, unread counts, read positions, folder and pin state, refresh progress |
| chat_message | Recent message IDs mapped to chats, for processing deletes. No message bodies |
| access_hash, peer, source_alias, bot_peer | Telegram peer IDs, addressing hashes, usernames, source references with their other names, and what is known of requests to join |
| update_state, channel_state, run_state | Update positions and restart recovery |
| bot_action | Request hashes, keys, targets, Telegram random IDs, states and compact receipts. What may have happened without an answer is never pruned, but becomes `uncertain` after a day, and its text is deleted |
| action_part | The messages of a text that goes out in several, with the text of each until the last one has arrived. A text that stopped in the middle keeps it until its key sends the rest |
| cap_use, cap_recipient | Writes that count against the caps, and the people written to in the last 30 days |
| job, job_source, job_record | Research requests, progress, temporary records and results. Completed results can include matched text and links |
| outbox | Delivery text, random IDs and delivery outcomes |
| account_identity | Which Telegram user each account is: the id, whether it is a person or a bot, and when it last connected |
| owner_question | Owner, caller, key, button choices, reply, deadline and edit state. The formatted card is cleared after the edit. Records expire with bot events |
| bot_owner | Each bot account's paired owner: Telegram id, name and when they paired |
| approval | Writes waiting for, or decided by, the owner: who asked, the action and chat, the payload's hash and, until it ends, the payload itself |
| saved_sent, saved_read | The numbers of messages Gramux sent to each person's Saved Messages, and up to where answers there were read. No message bodies |
| oauth_client, oauth_request, oauth_choice, oauth_token | Remote clients, their requests to connect with the buttons you were shown, and the hashes of their tokens, with the access each was given |
| bot_deleted, bot_press, bot_event, bot_approval_press | The numbers of deleted messages, presses of the bot's buttons, inline queries and group changes, and presses on approval cards until they are taken |
| bot_message, bot_chat | What bot accounts received: text, sender, media kind and reply, per chat, and when each chat was first kept. Kept for `bot_messages_days` |
| file | Which chat each file in the managed files folder came from, its size and when it was saved |
| audit | Every write an agent made and every refused call: time, access, account, action, chat, outcome, message ids and the request hash. No message text. Kept for `audit_days` |

Ordinary history reads do not archive the conversation they return, but research can store text independently. Avoid putting private text in retry keys. What is deleted by age is under [Retention](#retention). A file that waits for your approval is copied to `FILES/.staging/`, readable only by you, and removed when the approval ends. Telegram login sessions, external authorization sources, the configuration, token files, logs and downloaded files are stored separately.

### What fills the database

Every database has the same tables, and what the configuration doesn't use stays empty. A light-only instance writes little: access_hash, bot_action and the audit log. Until it disconnects, it keeps the most recent dialog page from each folder in memory. Normal accounts also store update checkpoints and chat metadata.

- **Bot interaction** fills bot_peer, and research and join permissions fill peer.
- **The job worker** runs only when at least one token has the research scope. A reload that removes a grant ends its outstanding research. If no worker started, restart after adding research access.
- **Disabling a feature** keeps its data.

## Webhooks

Webhooks post an account's changes (new, edited and deleted messages, and gaps) as JSON to your own receivers, such as n8n or a script. They are set only in the config, never by agent tokens:

```json
"webhooks": [
  {
    "name": "n8n",
    "url": "https://n8n.example.com/webhook/telegram",
    "secret_file": "n8n.secret",
    "account": "qr",
    "chats": ["user:123456789", "channel:1234567890"],
    "kinds": ["new", "edit"]
  }
]
```

- **`url`** must be https, or plain http to this machine (`127.0.0.1`, `localhost`).
- **`chats`** lists the chats to post, by id; `["*"]` posts every chat.
- **`kinds`** filters by kind (`new`, `edit`, `delete`, `gap`); omit it for all. A gap that names no chat goes to every hook.
- **`account`** needs the update stream, so it can't be a bot or in light mode. A webhook keeps its account connected all the time.
- **`secret_file`** must hold at least 16 characters and be readable only by you. Create one with `(umask 077 && openssl rand -hex 32 > n8n.secret)`. If others can read it, Gramux refuses it and prints the command that fixes it.

Each post looks like this:

```json
{"hook": "n8n", "account": "home/qr", "delivery_id": "n8n/1a2b3c4d-41",
 "changes": [{"kind": "new", "chat": "user:1", "chat_title": "Alice", "message": {"id": 5, "text": "hi"}, "at": "..."}]}
```

It comes with these headers:

- `X-Gramux-Delivery` repeats `delivery_id`.
- `X-Gramux-Timestamp` is the Unix time of the attempt.
- `X-Gramux-Signature` is `sha256=` followed by the hex HMAC-SHA256 of `timestamp + "." + body` under the secret. Check it, and reject old timestamps.

How delivery behaves:

- **Retries until 2xx:** a post is sent again, with backoff up to a minute, until the receiver answers 2xx. Delivery is at least once, so drop repeats by `delivery_id`.
- **Explicit resets:** the first post after the service starts carries `"reset": "started"`, because changes made while it was down can't be told. A receiver away longer than the log keeps gets `"reset": "overrun"` instead of the lost changes.

## Metrics

With `metrics_listen` set (a loopback `host:port`; off by default), `/metrics` serves Prometheus text:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `gramux_calls_total` | counter | `tool`, `outcome` | Tool calls answered |
| `gramux_call_seconds_sum` | counter | `tool`, `outcome` | Time spent in them, in seconds |
| `gramux_telegram_calls_total` | counter | `method` | Requests to Telegram, by method |
| `gramux_account_up` | gauge | `account` | 1 while the account is connected |
| `gramux_reconnects_total` | counter | `account` | Reconnects since the start |
| `gramux_flood_waits_hour` | gauge | `account` | Flood waits in the last hour |
| `gramux_goroutines` | gauge | | Goroutines of the process |
| `gramux_jobs_queued` | gauge | | Research jobs waiting for a worker |
| `gramux_wal_bytes` | gauge | | Size of the database's write-ahead log |

Accounts are numbered as `/admin/status` numbers them, not by name. No metric holds a message, a name or a token.

## Administration

The default listener is loopback. `GET /healthz` checks the process. `GET /readyz` checks storage, the job worker and shutdown state. Administrative calls require a bearer token with the accounts scope.

| Method | Path |
|---|---|
| GET | /admin/accounts |
| GET | /admin/accounts/{id} |
| GET, POST | /admin/accounts/{id}/login |
| POST | /admin/accounts/{id}/login/phone, /login/code, /login/resend |
| POST | /admin/accounts/{id}/login/password |
| POST | /admin/accounts/{id}/login/repair |
| POST | /admin/accounts/{id}/logout |
| GET | /admin/bots |
| GET | /admin/status |
| POST | /admin/reload (an owner's token) |
| POST | /admin/oauth/open, /admin/oauth/close (an owner's token) |
| GET | /admin/stats |

Stats report the number of visible accounts, process goroutines and writes with an unknown outcome. Agent operations use /mcp. On the live engine, GET of the login route can connect an idle account.
