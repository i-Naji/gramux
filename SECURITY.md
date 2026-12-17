# Security

Please report a vulnerability privately: open the repository's **Security** tab on GitHub and choose **Report a vulnerability**. Don't open a public issue for it. Say which version you use and how to reproduce the problem, and leave out tokens, session files and messages.

Fixes go into the newest release.

## What Gramux protects, and what not

Gramux keeps an agent inside its access: the accounts, chats and actions you gave it, and the approvals you asked for. A way around that is a vulnerability.

It can't protect you from a program that runs as your user. Such a program can read the session files, the tokens and the database. Anyone who has a session file can use that Telegram account, so treat backups of it like a password.
