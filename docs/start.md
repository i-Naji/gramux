# First steps

[Gramux](../README.md)

At the end of this page your agent has read something in your Telegram. The commands use Claude Code. For Codex, write `codex` where they say `claude`.

You need `gramux` [installed](../README.md#install), and two terminals.

## 1. Get an API ID

Telegram asks every program that signs in to an account for an API ID.

1. Open [my.telegram.org/apps](https://my.telegram.org/apps) and enter your phone number. The code arrives in Telegram, not by SMS.
2. If it asks you to create an application, any title and short name will do.
3. Keep the page open. You need `api_id`, a number, and `api_hash`, 32 letters and digits. Neither is a bot token.

Gramux needs both each time it starts, so put them in a file that only you can read:

```sh
mkdir -p ~/.config/gramux
touch ~/.config/gramux/env
chmod 600 ~/.config/gramux/env
```

Open `~/.config/gramux/env` in an editor and add two lines with your values:

```sh
export TELEGRAM_API_ID=your-api-id
export TELEGRAM_API_HASH=your-api-hash
```

<details>
<summary>In PowerShell</summary>

Save both values for your user instead of making a file:

```powershell
setx TELEGRAM_API_ID your-api-id
setx TELEGRAM_API_HASH your-api-hash
```

Then open a new terminal. Leave out the line that starts with `. ~/.config` on the rest of this page.

</details>

## 2. Connect your account

In the first terminal:

```sh
. ~/.config/gramux/env
gramux setup --client claude
```

Press Enter to take the suggested answer, except here:

- **Chats to read:** type `me`. That is your Saved Messages, a safe place to begin.
- **Write these changes** and **Start Gramux and show the Telegram QR code now:** answer `y`.

On your phone, open Telegram, go to Settings → Devices → Link Desktop Device and scan the code. If your account has a two-step password, the terminal asks for it.

Wait for `main is connected`. Leave this terminal open: your agent needs the service running.

## 3. Ask your agent

Open a new Claude Code session in the second terminal and ask:

> Summarize my last five Saved Messages.

If the agent has no Telegram tools, type `/mcp` in the session to see whether the client loaded `telegram`. Then run `gramux doctor --access claude`, which checks Gramux's side.

## 4. Let it read a chat

Ask the agent:

> List my chats with unread messages, with their IDs.

Pick one, and give its ID to this command. The list replaces the old one, so keep `me` in it:

```sh
gramux access add claude --account main --chats me,user:123 --replace-access
```

When it says that the change takes effect now, ask:

> Summarize the last day in user:123.

The messages stay unread. `forbidden` means that the chat isn't on the list: `gramux access list` shows it.

That's all you need. [Agents and permissions](agents.md) explains how to let an agent reply.

## Next time

```sh
. ~/.config/gramux/env
gramux serve
```

You don't have to scan again. To start Gramux with the computer, [run it as a service](operations.md#running-as-a-service).

To undo all this, see [disconnect](../README.md#disconnect).

## Optional: pair your own bot

With a bot, the agent can ask you things on Telegram, and you can approve what it sends.

Create a bot with [@BotFather](https://t.me/BotFather) (`/newbot`). Make a private file for its token, open it in an editor and paste the token:

```sh
touch ~/.config/gramux/mybot.token
chmod 600 ~/.config/gramux/mybot.token
```

In PowerShell, run `notepad "$HOME\.config\gramux\mybot.token"` instead. Files in your own folder are already private.

Stop Gramux with Ctrl-C. In the same terminal, add the bot:

```sh
gramux account add mybot --bot-token-file ~/.config/gramux/mybot.token
```

Let the agent use it. Put your own list from step 4 after `--chats`, because the command replaces the whole access:

```sh
gramux access add claude --account main --chats me,user:123 --allow-owner --owner-bot mybot --replace-access
```

Start Gramux again with `gramux serve`.

In the second terminal:

```sh
gramux login --account mybot
```

It prints a link. Open it on your phone and press **Start**. Whoever opens it first becomes the bot's owner, so don't share it. Check that the name after `paired with` is yours.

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
