# Docker Compose deployment profiles

Each profile is self-contained and builds its CloudPing application images from the local source tree. No profile pulls a prebuilt CloudPing image from GHCR. Docker still needs upstream base images and package dependencies unless they are already cached.

| Profile | Status | Components | Public inputs |
| --- | --- | --- | --- |
| [`profile-0`](profile-0/) | Available | 1 hub + 1 agent; host curl; MaxMind MMDB | City/ASN MMDB files |
| [`profile-1`](profile-1/) | Available | profile-0 + Hub-hosted embedded Web/SSO + Caddy | Web domain, GitHub OAuth App |
| [`profile-2`](profile-2/) | Available | profile-1 + TUI + Hub-hosted MCP + Telegram bot | Web/bot/MCP domains, GitHub OAuth App, Telegram bot token |
| [`profile-3`](profile-3/) | **Unavailable draft** | profile-2 + external MRT + Cloudflare Email Routing/Worker integration points | Not supported yet |

Profiles 1–3 run a one-shot `sso-import` service that loads GitHub and visitor into MongoDB; profile-0 imports visitor. The Hub watches the collection and applies changes without restarting. The login page reads the current list from `/api/login/providers`. Unauthenticated API/Web requests outside the login/static whitelist are still rejected.

All profiles use JWT-over-QUIC for the local agent, not mTLS. Each `setup.sh` creates only server-auth TLS material and separates hub signing keys, agent registration tokens, and adapter credentials. Profile-3 is the exception: its setup intentionally exits non-zero because the external MRT and Cloudflare email dependencies are not ready.

Profile-2 and the profile-3 draft route `https://YOUR_DOMAIN/api/mcp` and `https://YOUR_MCP_DOMAIN/api/mcp` through Caddy on ports 80/443 to `hub:8082`; the dedicated MCP hostname exposes only that path. There is no standalone MCP container or `:8090` listener. The Hub-hosted MCP endpoint uses protocol version `2026-07-28` over Streamable HTTP. Tools are `ping`, `traceroute`, `ip-query`, `task-get`, and `task-cancel`; resources are `cloudping://sources`, `cloudping://ipinfo-providers`, and `cloudping://tasks/{taskID}`.

Profile-2 setup signs `MCP_CLIENT_JWT_TOKEN` with the Hub `JWT_SECRET`; no MCP upstream credential is generated. `MCP_JWT_SECRET` is retained only for the Telegram bot `/token` handler, and the bot never receives `JWT_SECRET`.

Start with the README in the selected profile directory. In particular, review profile-2's warning that the current Telegram `/token` handler allows any private-chat user to obtain a non-expiring token in the separate Bot-only signing domain. Private chat alone is not an owner allowlist, and this flow is not the source of the setup-generated Hub MCP client credential.
