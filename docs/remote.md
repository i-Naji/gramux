# Remote clients

[Gramux](../README.md)

claude.ai, ChatGPT and other clients that don't run on your computer connect with OAuth, and you approve each one on Telegram. You need a [paired bot](start.md#optional-pair-your-own-bot) and an https address.

## Connect one

1. Make the service reachable over https, for example with Cloudflare Tunnel or Tailscale Funnel to its listen address.
2. In the configuration, name that address and the accesses a remote client may be given:

   ```json
   "owner_bot": "mybot",
   "oauth": {"issuer": "https://gramux.example.com", "accesses": ["claude"]}
   ```

3. Restart Gramux: `gramux service restart`, or stop and start `gramux serve`.
4. Allow new clients to connect for ten minutes:

   ```sh
   gramux oauth open
   ```

   `--minutes` takes up to 60, and `gramux oauth close` ends it sooner.

5. In the client, add `https://gramux.example.com/mcp` as a connector.

A page opens in your browser and waits. Your bot sends you the client's name, where it returns to and a button for each access. The page and the message show the same 4-character code. Approve only a request that you started yourself, just now, with the same code.

## What the client gets

The client gets the access you chose, with its chats, limits and expiry. Its token lasts an hour and renews itself for as long as the client comes back within 30 days.

If you rotate, rename or change the access, or stop offering it, the client is disconnected. Run `gramux oauth open` and connect it again. A later expiry doesn't disconnect it.

| Command | What it does |
|---|---|
| `gramux oauth list` | Clients and what they hold |
| `gramux oauth revoke CLIENT_ID` | End one at once |

If a refresh token is used twice, Gramux takes it for stolen and ends the connection. That can also happen when two processes share one connection, or when a client repeats a request after losing the answer. Connect again, and give each process its own connection.

## Who can knock

Strangers who find the address get `403`, and you hear nothing. Only while `gramux oauth open` runs can new clients ask: at most three at a time, one request from each. Clients that are already connected work all the time.

Your own owner access is never offered. Gramux requires PKCE (S256), and redirect addresses must be https or point to this computer.

With several tenants, write `tenant/name` in `oauth.accesses`. All of them must be in one tenant, whose bot asks you.
