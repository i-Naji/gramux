# Changelog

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
