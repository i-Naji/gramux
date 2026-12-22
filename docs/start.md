# First steps

[Gramux](../README.md)

At the end of this page your agent has read something in your Telegram. The commands use Claude Code. For Codex or Cursor, write `codex` or `cursor` where they say `claude`. Install the client first: Gramux connects Claude Code and Codex through their own commands.

You need `gramux` [installed](../README.md#install), and two terminals.

## 1. Get an API ID

Telegram asks every program that signs in to an account for an API ID.

1. Open [my.telegram.org/apps](https://my.telegram.org/apps) and enter your phone number. The code arrives in Telegram, not by SMS.
2. If it asks you to create an application, any title and short name will do.
3. Keep the page open. You need `api_id`, a number, and `api_hash`, 32 letters and digits. Neither is a bot token.

Setup asks for both once and keeps them: the ID in the configuration, the hash in a file beside it that only you can read.

## 2. Connect your account

```sh
gramux setup --client claude
```

Press Enter to take the suggested answer, except here:

- **api_id** and **api_hash:** paste them from the page. The hash isn't shown as you type.
- **Chats to read:** type `me`. That is your Saved Messages. The agent can then read all of them, so if you keep private things there, name another chat.
- **Write these changes:** answer `y`.
- **Run Gramux in the background, now and at every login:** press Enter. It keeps running when you close the terminal.

On your phone, open Telegram, go to Settings → Devices → Link Desktop Device and scan the code. If your account has a two-step password, the terminal asks for it. If you can't scan, [sign in with your phone number](accounts.md#with-your-phone-number).

Wait for `main is connected`.

## 3. Ask your agent

Open a new Claude Code session in the second terminal, or reopen Cursor, and ask:

> Summarize my last five Saved Messages.

If you chose another chat in step 2, ask about that one. If you pressed Enter there, the agent sees only your chat list: go on with step 4.

If the agent has no Telegram tools, type `/mcp` in the session to see whether the client loaded `telegram`. Then run `gramux doctor --access claude`, which checks Gramux's side.

## 4. Let it read a chat

Ask the agent:

> List my chats with unread messages, with their IDs.

Pick one, and give its ID to this command:

```sh
gramux access allow claude read user:123
```

When it says that the change takes effect now, ask:

> Summarize the last day in user:123.

The messages stay unread. `forbidden` means that the chat isn't on the list: `gramux access show claude` shows it. `gramux access remove claude read user:123` takes it off again.

That's all you need. [Agents and permissions](permissions.md) explains how to let an agent reply, or read everything but some chats.

## Next time

There is nothing to do: Gramux starts at login. `gramux status` shows how it is, and `gramux service stop` stops it.

If you chose not to run it in the background, start it with `gramux serve` and keep that terminal open. You don't have to scan again.

To undo all this, see [disconnect](../README.md#disconnect).

## Optional: pair your own bot

With a bot, the agent can ask you things on Telegram, and you can approve what it sends.

Create a bot with [@BotFather](https://t.me/BotFather) (`/newbot`). Make a private file for its token, open it in an editor and paste the token:

```sh
touch ~/.config/gramux/mybot.token
chmod 600 ~/.config/gramux/mybot.token
```

In PowerShell, run `notepad "$HOME\.config\gramux\mybot.token"` instead. Files in your own folder are already private.

Add the bot. Say yes when it asks to restart Gramux and sign in:

```sh
gramux account add mybot --bot-token-file ~/.config/gramux/mybot.token
```

It prints a link. Open it on your phone and press **Start**. Whoever opens it first becomes the bot's owner, so don't share it. Check that the name after `paired with` is yours. If Gramux doesn't run in the background, restart it yourself and get the link with `gramux login mybot`.

Let the agent use it. This command sets the whole access anew, so put your own list from step 4 after `--chats`:

```sh
gramux access add claude --account main --chats me,user:123 --allow-owner --owner-bot mybot --replace-access
```

Restart Gramux once more, because the owner bot is new: `gramux service restart`.

Then, in a new agent session:

> Use ask_owner to ask me tea or coffee.

Tap an answer on your phone, and the agent tells you what you chose.

## Optional: answer permission prompts on your phone

When Claude Code or Codex asks whether it may run a command, your bot can ask you on Telegram. The command then goes to Telegram. Gramux holds back what looks like a secret, but it can miss one.

```sh
gramux hook install --client claude
gramux hook on --for 1h
gramux hook test claude
```

The test sends a sample command, a question and a plan, and runs nothing. Afterwards, open a new session. In Codex, also review the command in `/hooks` and trust it.

`gramux hook off` stops it at once. [More about prompts](owner-bot.md#permission-prompts).
