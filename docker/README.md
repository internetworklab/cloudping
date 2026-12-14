# Docker Compose deployment profiles

Each profile is self-contained and builds its CloudPing application images from the local source tree. No profile pulls a prebuilt CloudPing image from GHCR. Docker still needs upstream base images and package dependencies unless they are already cached.

| Profile | Status | Components | Public inputs |
| --- | --- | --- | --- |
| [`profile-0`](profile-0/) | Available | 1 hub + 1 agent; host curl; MaxMind MMDB | City/ASN MMDB files |
| [`profile-1`](profile-1/) | Available | profile-0 + embedded-Web gateway + Caddy | Web domain, GitHub OAuth App |
| [`profile-2`](profile-2/) | Available | profile-1 + TUI + MCP + Telegram bot | Web/bot/MCP domains, GitHub OAuth App, Telegram bot token |
| [`profile-3`](profile-3/) | **Unavailable draft** | profile-2 + external MRT + Cloudflare Email Routing/Worker integration points | Not supported yet |

GitHub is the only public third-party OAuth provider in profiles 1–3. The visitor login at `/login/as/visitor` remains available as a fallback, but unauthenticated API/Web requests are still rejected.

All profiles use JWT-over-QUIC for the local agent, not mTLS. Each `setup.sh` creates only server-auth TLS material and separates hub signing keys, agent registration tokens, and adapter credentials. Profile-3 is the exception: its setup intentionally exits non-zero because the external MRT and Cloudflare email dependencies are not ready.

Start with the README in the selected profile directory. In particular, review profile-2's warning that the current Telegram `/token` handler allows any private-chat user to obtain a non-expiring MCP token; private chat alone is not an owner allowlist.
