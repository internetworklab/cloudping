# CloudPing profile-2: Web, TUI, MCP and Telegram bot

This single-host profile runs one MongoDB single-node replica set, one hub with built-in MCP, one local agent, one independently scalable IPInfo provider, the embedded-Web auth gateway, TUI, Telegram bot, and a Caddy edge. Every CloudPing image is built locally; no GHCR image is used. MongoDB is required by the Hub and is initialized through its health check before Hub startup.

> **Web adapter migration window:** the legacy browser probe adapter is temporarily incompatible with the current Hub. TUI/Email and Telegram Bot use the `/v1` Task service, and the Hub-hosted MCP endpoint uses the same service in process. Legacy `/ping` and `/conns` have been removed.

## Architecture and trust boundaries

```text
DOMAIN      → Caddy → /api/* (strip /api, unbuffered) → hub:8082
                    → /mcp (unbuffered)              → hub:8082
                    → everything else                 → gateway:8092 (embedded Web)
BOT_DOMAIN  → Caddy → bot:8083
MCP_DOMAIN  → Caddy → hub:8082/mcp
localhost   → TUI :8088 (authentication=none; loopback only)
agent       → JWT-over-QUIC → hub:18448
ipinfo      → JWT-over-QUIC → hub:18448 → cloudping.ipinfo.v1 DataChannel
hub         → required MongoDB rs0 → tasks / events / change streams
```

- `cloudping-profile-2:local` is built from the repository root only by the `hub` Compose service. Agent, IPInfo provider, gateway, TUI, and bot reuse that image. The Hub serves MCP directly; there is no standalone `mcp` container or `:8090` listener.
- `cloudping-web-profile-2:local` is built from `web/Dockerfile` target `prod-caddy` and is used only as the public Caddy edge. Its static files are not in the request path.
- The gateway serves its embedded frontend and has no `--default-backend`; there is no internal static listener or proxy loop.
- Both frontend builds enable GitHub as the only third-party OAuth button and retain the visitor fallback at `/login/as/visitor`; Route Query remains disabled.
- Hub and gateway share `JWT_SECRET`. The Hub-hosted MCP endpoint uses Hub JWT authentication, and setup signs `MCP_CLIENT_JWT_TOKEN` with the same Hub key. Agent and IPInfo provider receive only `AGENT_JWT_TOKEN` and the server CA, never a signing key or server private key. IPInfo credentials and MMDB files belong only to the provider, not the agent.
- Bot `/token` alone uses the independent `MCP_JWT_SECRET`; it is not the Hub MCP signing key. Bot never receives `JWT_SECRET`.
- TUI and bot use separate upstream tokens signed by the hub key. `API_JWT_TOKEN` is reserved for smoke tests and `MCP_CLIENT_JWT_TOKEN` for an MCP client; there is no MCP upstream token.

The Compose file uses the repository's root and Web Dockerfiles directly. Their shared build script applies all six login URL ARGs, including explicit empty values for the disabled third-party providers.

## 1. Prepare DNS and credentials

Create three distinct public DNS names pointing to this host:

- `DOMAIN`: Web, `/api`, and `/mcp`;
- `BOT_DOMAIN`: Telegram webhook;
- `MCP_DOMAIN`: alternate public hostname for the same Hub-hosted MCP Streamable HTTP endpoint.

Public TCP 80 and 443 must reach Caddy for ACME and HTTPS. UDP 443 is optional HTTP/3 support. Do not expose ports 8082, 8092, or 8083 publicly.

Create a GitHub OAuth App with:

```text
Homepage URL:                  https://YOUR_DOMAIN/
Authorization callback URL:    https://YOUR_DOMAIN/login/as/github/auth
```

Use BotFather to create a Telegram bot and obtain its token. The bot container sets the webhook itself at startup; a separate manual `setWebhook` call is not needed.

Download **GeoLite2-City.mmdb** and **GeoLite2-ASN.mmdb** from the [official MaxMind GeoLite2 page](https://dev.maxmind.com/geoip/geolite2-free-geolocation-data/). A MaxMind account/license and adherence to its terms are required. Place them at `mmdb/GeoLite2-City.mmdb` and `mmdb/GeoLite2-ASN.mmdb`; hub and the IPInfo provider mount that directory read-only; the agent does not.

Then prepare the environment:

```bash
cd docker/profile-2
cp .env.example .env
chmod 600 .env
```

Fill at least `DOMAIN`, `BOT_DOMAIN`, `MCP_DOMAIN`, both GitHub OAuth values, and `TG_BOT_TOKEN`. Leave generated secrets and tokens empty for the first setup.

## 2. Initialize and start

Prerequisites: Bash, Docker with the Compose plugin, OpenSSL, `curl`, `jq`, and standard Unix tools.

```bash
./setup.sh
docker compose up -d --build
docker compose ps
```

`setup.sh` requires an existing `.env` and:

1. Preserves existing `JWT_SECRET`, `MCP_JWT_SECRET`, and `TG_WS_SECRET`, generating any that are empty.
2. Creates and reuses a server-auth TLS certificate for `cloudping-hub.internal`, `hub`, `localhost`, and `127.0.0.1`. This is **not mTLS**, and the CA private key is temporary.
3. Runs `docker compose build hub`, then uses that local root image to sign all five tokens for 30 days (`720h`). The Dockerfiles provide local version metadata when CI-generated files are absent.
4. Updates `.env` atomically with mode 0600 and never prints secret values.

The subsequent `up --build` builds the local web/Caddy image and starts the profile. It may take time because both frontends are compiled locally.

### Smoke tests

Load values into the current shell without printing them:

```bash
set -a
. ./.env
set +a

curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "https://${DOMAIN}/api/v1/sources" | jq .

docker compose exec -T \
  -e CLOUDPING_JWT_TOKEN="${API_JWT_TOKEN}" \
  agent /usr/local/bin/globalping cli --hub-url=http://hub:8082 \
  ping --source="${NODE_NAME}" --transport=ndjson -c 2 1.1.1.1
```

Open `https://DOMAIN/login` and complete GitHub login or the visitor fallback. The API route and Web gateway enforce separate JWT validation boundaries: unauthenticated requests are rejected, but valid visitor sessions are accepted.

## 3. Local TUI and email status

TUI uses `--authentication=none` and is published only to `127.0.0.1`. Do not change the host binding to `0.0.0.0` without adding an authentication layer. Its `/cli` and `/mail` handlers execute bounded Ping, Traceroute, and Source commands through the `/v1` Task service and return final plain text.

**This profile does not include or configure Cloudflare Email Routing, an Email Worker, Cloudflare Access, or any Cloudflare Worker environment.** The local `/mail` listener does not turn the profile into an email deployment.

## 4. MCP client

The Hub serves the same MCP endpoint through either public hostname:

```text
https://YOUR_MCP_DOMAIN/mcp
https://YOUR_DOMAIN/mcp
Authorization: Bearer MCP_CLIENT_JWT_TOKEN
```

The endpoint uses MCP protocol version `2026-07-28` over Streamable HTTP. Its tools are `ping`, `traceroute`, `ip-query`, `task-get`, and `task-cancel`. Its resources are `cloudping://sources`, `cloudping://ipinfo-providers`, and `cloudping://tasks/{taskID}`. `task-get` and Task resources paginate events with `after_stream_seq` and `limit`; continue with `next_after_stream_seq` while `has_more` is true.

For a client that supports remote Streamable HTTP servers and static headers, the generic configuration shape is:

```json
{
  "mcpServers": {
    "cloudping": {
      "url": "https://YOUR_MCP_DOMAIN/mcp",
      "headers": {
        "Authorization": "Bearer YOUR_MCP_CLIENT_JWT_TOKEN"
      }
    }
  }
}
```

Use the generated `MCP_CLIENT_JWT_TOKEN` from `.env`; setup signs it with the Hub `JWT_SECRET`. Do not commit it or place it in a shared client configuration. Consult the specific MCP client's documentation for remote-server configuration.

## 5. Telegram operation

Once DNS, Caddy, and `TG_BOT_TOKEN` are correct, starting the bot registers:

```text
https://YOUR_BOT_DOMAIN/
```

The webhook secret is the generated `TG_WS_SECRET`. `/ping`, `/trace`, and `/list` use bounded `/v1` Task execution and return one final plain-text frame; `/probe` is retired. Upstream calls use only `BOT_UPSTREAM_JWT_TOKEN`.

`/token` remains a Bot-only token issuer signed with `MCP_JWT_SECRET`; it does not issue the setup-generated `MCP_CLIENT_JWT_TOKEN` used for Hub MCP authentication. **Security warning:** the current handler checks only that the command arrives in a private chat; it does not restrict the Telegram user ID. Any Telegram user who can private-chat this public bot can obtain a non-expiring token in this separate Bot signing domain. Private chat is not an owner allowlist, and this flow must not be presented as a way to obtain the Hub MCP credential. Rotate `MCP_JWT_SECRET` to revoke bot-issued tokens; rotate `JWT_SECRET` and rerun setup to replace the Hub MCP client token.

## 6. Renew tokens and certificates

All setup-generated tokens expire after 30 days. Renew them, then recreate containers. Existing complete certificates are reused until you deliberately replace them:

```bash
./setup.sh
docker compose up -d --build --force-recreate
```

Update MCP clients with the new `MCP_CLIENT_JWT_TOKEN`. Existing Web sessions may remain valid until their own expiry if `JWT_SECRET` was preserved.

To rotate a signing or webhook secret, empty the corresponding `JWT_SECRET`, `MCP_JWT_SECRET`, or `TG_WS_SECRET` line in `.env`, rerun setup, and recreate services. Rotating `JWT_SECRET` invalidates hub/gateway sessions and all hub-signed tokens, including `MCP_CLIENT_JWT_TOKEN`; rotating `MCP_JWT_SECRET` invalidates only bot `/token` output.

## Security notes

- `.env` and `certs/peer-key.pem` are sensitive. Never commit or copy them to agent nodes. The CA private key exists only in a temporary setup directory.
- Agent receives only its token and uses the explicit `--insecure` local-test switch; no private CA is generated or mounted. Hub never receives `MCP_JWT_SECRET`, and bot never receives `JWT_SECRET`.
- Agent default external IPInfo endpoints that could receive bearer tokens are explicitly disabled. Hub and agent use the local MaxMind MMDB files.
- The example agent has no restrictive `--respond-range` or `--domain-respond-range`; add target policy appropriate to your network before exposing the service to untrusted users.
- Keep Caddy's `/data` and `/config` volumes to retain ACME certificates and state.
- This is a functional single-host profile, not a production security baseline. Add firewall policy, backups, monitoring, image/digest lifecycle management, and a secret rotation process appropriate to your deployment.
