# CloudPing profile-3 — **UNAVAILABLE / 暂不开放**

> **UNAVAILABLE:** This directory is a configuration draft, not a supported or verified deployment. `setup.sh` intentionally exits non-zero without generating certificates, secrets, tokens, or images. Do not interpret the Compose file as a deployment success path. There are no startup instructions for this profile.

Profile-3 records the planned extension points on top of profile-2: an external MRT query backend, Cloudflare Access in front of TUI, and the account-side email chain. It does **not** provide MRT, PostgreSQL, MRT ingest, Cloudflare Email Routing, an Email Worker deployment, or a Cloudflare account configuration.

Use profile-2 for the runnable local Web/TUI/Telegram profile with Hub-hosted MCP.

## Draft topology

```text
DOMAIN      → Caddy → Hub embedded Web / /api / Hub MCP (/api/mcp)
BOT_DOMAIN  → Caddy → Telegram bot
MCP_DOMAIN  → Caddy → only hub:8082/api/mcp (same Hub MCP; other paths 404)
TUI_DOMAIN  → Cloudflare Access → Caddy → TUI :8088 (authentication=cloudflare)
hub         → required MongoDB rs0 (included in the draft Compose topology)
hub         → optional /api/proxy/mrt → external MRT HTTP backend

Email Routing → workers/email → Cloudflare Access service token
              → https://TUI_DOMAIN/mail → TUI → hub
```

There is no standalone `mcp` service or `:8090` listener. The draft routes `https://YOUR_DOMAIN/api/mcp` and `https://YOUR_MCP_DOMAIN/api/mcp` through Caddy on public ports 80/443 to `hub:8082`; the dedicated MCP hostname rejects other paths. The Hub-hosted endpoint uses MCP protocol version `2026-07-28` over Streamable HTTP, with tools `ping`, `traceroute`, `ip-query`, `task-get`, and `task-cancel`, and resources `cloudping://sources`, `cloudping://ipinfo-providers`, and `cloudping://tasks/{taskID}`.

The Compose file retains the profile-2 local-build model:

- only `hub` declares the root build;
- all Go services reuse the profile-3 local root image;
- the public edge uses upstream `caddy:2` and forwards `/api` unchanged and unbuffered;
- Hub serves embedded Web and SSO/visitor directly, with no gateway or static backend;
- GitHub is the only third-party OAuth login URL build ARG, while `/api/login/as/visitor` remains the visitor fallback;
- `NEXT_PUBLIC_ENABLE_ROUTE_QUERY=false` remains the default even in this draft.

The Compose draft uses the repository's root Dockerfile, which applies all six login URL build ARGs inline. Unauthenticated requests remain disabled outside the login/static whitelist, while visitor JWT subjects are accepted. MCP uses Hub JWT authentication: `MCP_CLIENT_JWT_TOKEN` denotes a Hub-signed client credential, while `MCP_JWT_SECRET` remains solely the Bot `/token` signing key. The bot never receives `JWT_SECRET`, and no MCP upstream credential is used.

## 1. External MRT integration point

The hub draft adds:

```text
--mrt-query-service-backend-url=${MRT_QUERY_SERVICE_BACKEND_URL}
--mrt-query-service-bearer-token=MRT_QUERY_SVC_JWT
```

`MRT_QUERY_SERVICE_BACKEND_URL` is the base HTTP(S) URL of an independently operated compatible MRT service. Hub strips its internal `/proxy/mrt` mount prefix before proxying, so a public request such as:

```text
/api/proxy/mrt/providers
```

maps to the external backend's `/providers`. `MRT_QUERY_SVC_JWT` is sent as its bearer token when configured.

This directory deliberately has **no** MRT server, PostgreSQL database, schema migration, RIB ingest job, systemd timer, or data source configuration. A compatible `mrtparse-stream` deployment, its database generations, credentials, network policy, and version compatibility must be designed and validated separately. Setting a URL alone is not an MRT deployment.

The frontend Route Query switch remains `false`; enabling it would require a separate, deliberate frontend rebuild after the backend is operational.

## 2. TUI Cloudflare Access draft

Unlike profile-2, the TUI draft uses:

```text
--authentication=cloudflare
--cloudflare-team-name=${CF_TEAM_NAME}
--cloudflare-aud-env=CF_TUI_SVC_AUD
```

The TUI receives `CF_TUI_SVC_AUD`, and Caddy adds a `TUI_DOMAIN` reverse-proxy route. A complete future deployment would require a Cloudflare Access application and policy for that hostname. TUI validates `Cf-Access-Jwt-Assertion` or the `CF_AUTHORIZATION` cookie; it does not replace Cloudflare Access itself.

The loopback TUI port mapping is retained only as a draft diagnostic surface. It still uses Cloudflare JWT validation and is not an unauthenticated bypass. Origin firewall/policy design must prevent unintended direct access and must be validated before any real deployment.

## 3. Email Routing and Worker are external account-side dependencies

No email container exists in this Compose file. A future email path would require all of the following outside Docker Compose:

1. Cloudflare Email Routing rules and verified sender/reply addresses.
2. A separately deployed `workers/email` Worker.
3. Cloudflare Access configured for the TUI mail endpoint.
4. A Cloudflare Access service token allowed by that application.
5. Worker Secrets Store bindings named `TUI_SERVICE_TOKEN_ID` and `TUI_SERVICE_TOKEN_SECRET`.
6. Worker variables including `UPSTREAM_MAIL_API_URL=https://TUI_DOMAIN/mail`, `REPLY_SENDER_EMAIL`, and optionally `REPLY_SENDER_NAME`.
7. DNS, email routing, reply delivery, and end-to-end raw MIME tests.

The Worker sends the service token ID/secret in `CF-Access-Client-Id` and `CF-Access-Client-Secret` headers, then posts the raw MIME message to TUI `/mail`. Those headers are consumed by Cloudflare Access at the edge; they are not TUI's upstream hub token.

The `.env.example` email fields are an **inventory of planned external settings only**. Compose does not consume `TUI_SERVICE_TOKEN_ID`, `TUI_SERVICE_TOKEN_SECRET`, or `REPLY_SENDER_EMAIL`. Real Worker credentials belong in Cloudflare's secret store, not in a Compose service environment or committed file.

## 4. Variable status

In addition to profile-2's required domains, GitHub OAuth credentials, Telegram token, MaxMind files, Bot-only signing key, and Hub-signed client token inventory, the draft records:

| Variable                        | Planned consumer              | Status                                            |
| ------------------------------- | ----------------------------- | ------------------------------------------------- |
| `MRT_QUERY_SERVICE_BACKEND_URL` | hub command                   | External integration point; blank by default      |
| `MRT_QUERY_SVC_JWT`             | hub environment               | Sensitive external backend bearer token; blank    |
| `TUI_DOMAIN`                    | Caddy                         | Planned public TUI hostname; blank                |
| `CF_TEAM_NAME`                  | TUI command                   | Cloudflare team name; blank                       |
| `CF_TUI_SVC_AUD`                | TUI environment               | Access application AUD; blank                     |
| `TUI_SERVICE_TOKEN_ID`          | External Worker/Secrets Store | Inventory only; not consumed by Compose           |
| `TUI_SERVICE_TOKEN_SECRET`      | External Worker/Secrets Store | Sensitive inventory only; not consumed by Compose |
| `UPSTREAM_MAIL_API_URL`         | External Worker configuration | Planned `https://TUI_DOMAIN/mail`; inventory only |
| `REPLY_SENDER_EMAIL`            | External Worker configuration | Inventory only; not consumed by Compose           |

## 5. Work required before this profile can become available

- Restore or deploy a compatible external MRT service and validate hub proxy paths and bearer authentication.
- Define PostgreSQL and ingest ownership, upgrades, backups, data retention, and monitoring outside this profile.
- Decide when and how Route Query can be enabled in the single root frontend/image build.
- Configure and test Cloudflare Access for TUI, including origin access restrictions.
- Deploy and test `workers/email`, Email Routing, Secrets Store bindings, service token policy, and reply delivery.
- Design a real setup/renewal process and validate every service end to end.
- Replace this draft with tested documentation only after those checks pass.

Until then, the non-zero `setup.sh` and the lack of startup steps are intentional safeguards against presenting this draft as a working deployment.
