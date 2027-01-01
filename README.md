# CloudPing

[![Build](https://github.com/internetworklab/cloudping/actions/workflows/build.yml/badge.svg)](https://github.com/internetworklab/cloudping/actions/workflows/build.yml)

CloudPing is a web-based ping and traceroute tool that provides an easy-to-use interface, giving users an intuitive view of network information such as how IP packets are routed and what the round-trip latency looks like. We believe that making these network tracing and diagnostic capabilities available via the cloud is a great idea — hence the name "CloudPing".

![main screenshot](docs/screenshots/screenshot_main.png)

## Features

- Current `/api/v1` Task and Hub MCP support: Ping with ICMP, UDP, or TCP SYN, Traceroute with ICMP or UDP, and DNS over UDP, TCP, RFC7858 DoT, or RFC8484 DoH (HTTP/2 and HTTP/3)
- Agent-local HTTP/1.1, HTTP/2, and HTTP/3 probe implementations are not yet exposed through the current `/api/v1` Task API or MCP
- DN42 Dual Stack support, Internet support
- Displaying IP information of many aspects, like ASN, Org name, City, Country, and probably Lat Lon
- QUIC for hub-agent communication support and NAT-traversal
- JWT authentication with multi-provider SSO login (GitHub, Google, Microsoft Entra ID, iEdon/Kioubit OIDC, and guest/visitor)
- Telegram Bot (`/ping`, `/traceroute`, and `/dns` use the `/api/v1` Task API)
- Email Interface (Interact via Email)
- Hub-hosted MCP (`/api/mcp`; stateless Streamable HTTP + JWT)
- Multiple GeoIP/IPInfo provider support: IPInfo.io, IP2Location.io, IPRegistry.co, and MaxMind MMDB
- BGP Route Lookup via MRT data
- Prometheus Metrics

### Client support matrix

This matrix covers probe and query types only. `Y` means the probe or query type is fully or reasonably fully usable, `Y[n]` means usable with a significant limitation described in note `n`, and `N` means unsupported. A blank cell means not applicable or not implementable in principle.

Ping includes ICMP, UDP, and TCP SYN probing. TCP targets carry an explicit port, such as `example.com:443` or `[2001:db8::1]:443`; CLI, TUI, and Bot select this mode with `ping --tcp`.

| Client | Ping | Traceroute | DNS | HTTP | IPInfo Query | MRT Route Query |
| --- | --- | --- | --- | --- | --- | --- |
| Web | Y | Y | Y | N | Y[1] | Y[2] |
| CLI | Y | Y | Y | N | Y[1] | N |
| Bot | Y[3] | Y[3] | Y[3] | N | N | N |
| TUI | Y[3] | Y[3] | Y[3] | N | N | N |
| MCP | Y[5] | Y[5] | Y[5] | N | Y[4] | N |

Some features remain unsupported because the project is in a transitional window of a broad, architecture-wide refactor, and migration is not yet complete.

Partial-support notes:

- [1] Web and CLI accept multiple IPs per query, but only one logical provider group per request; users cannot fan out one query to every provider at once.
- [2] Web exposes MRT only when `NEXT_PUBLIC_ENABLE_ROUTE_QUERY=true` is set at build time; the entry is hidden by default and requires a separately operated MRT service, PostgreSQL, and ingestion.
- [3] Bot and TUI accept one target per measurement and use bounded, non-streaming execution: at most five Ping/DNS rounds, two Traceroute rounds, four sources, four DNS resolvers, and 45 seconds, returning only the final text frame.
- [4] MCP accepts only one IP address per IPInfo query, although it can query selected or all providers.
- [5] MCP measurements are bounded to at most four sources and four targets, five Ping/DNS rounds, two Traceroute rounds, four DNS resolvers, and 45 seconds.

## Architecture

CloudPing separates access adapters, the hub, remote agents, and independent data services:

```text
Browser → Caddy ─→ /api/* (unchanged, unbuffered) → hub API + SSO/visitor
                 └→ everything else ───────────────→ hub embedded Next.js static assets

MCP client → Caddy ───────────→ hub /api/mcp (the only route on a dedicated MCP hostname)

Telegram → bot ────────────────┐
HTTP CLI client → TUI /cli ────┼→ hub → QUIC (default) or explicit WSS → agents
Email Routing → Email Worker ──┤
                     ↓         │
                  TUI /mail ───┘

hub → optional /api/proxy/mrt → independent MRT HTTP service → PostgreSQL + ingest
hub → dynamic IPInfo providers → configured upstreams or local MaxMind City/ASN MMDB
```

- The **hub** maintains the agent registry, authenticates API requests, and routes measurements. QUIC is the default signaling transport for agents, providers, and the task CLI; deployers can explicitly select WSS. Agent registration supports JWT-over-QUIC, mTLS-over-QUIC, and WebSocket control paths. Agents emit only raw probe observations; the hub performs best-effort rDNS/IPInfo enrichment with a configurable per-event budget (default `1s`).
- **IPInfo providers** are independent software components registered with `globalping ipinfo register`. They use the same WSS/QUIC control entries and a dedicated `cloudping.ipinfo.v1` WebRTC DataChannel. Multiple instances can share one logical provider name; the hub distributes queries across connected instances using stable rendezvous hashing. See `docs/Hub-IPInfo注入与动态Provider设计.md`.
- The **hub is the only Web/API process**. It serves the embedded Next.js static export, handles GitHub/other configured SSO and visitor sessions, validates JWTs, and exposes every dynamic public route below `/api`. `/login` is the static login page; login actions and profile/logout use `/api/login/*`. There is no `globalping web` command, gateway container, or separate Web image.
- The **Web UI** supports Source selection and Ping/Traceroute/DNS Tasks, including ICMP, UDP, and TCP SYN Ping plus UDP/TCP/DoT/DoH DNS, with WebRTC DataChannel event recovery and explicit remote cancellation. The main thread owns RTC/DataChannel state; a Dedicated Worker obtains a short-lived `/api/login/wt-ticket`, tries `/api/wt` first, and falls back to `/api/ws` signaling. Events commit and ACK in cursor order; browsers do not fall back to NDJSON or polling. HTTP creation remains hidden, while IP and MRT queries are independent. The Task API retains HTTP NDJSON streaming for CLI and other non-browser clients.
- **TUI and Bot** use the shared `/api/v1` Task API. TUI provides `/cli` and `/mail`. CloudPing does not run an SMTP/IMAP server; the optional email chain is Cloudflare Email Routing → `workers/email` → TUI `/mail` → hub. The removed public `/ping` and `/conns` endpoints are not available.
- **MCP** is hosted by the hub public listener at `/api/mcp`, inside the existing JWT/owner/rate-limit chain. There is no standalone MCP command/process, dedicated listener, or MCP upstream token. A dedicated MCP edge hostname exposes only `/api/mcp` and returns 404 for other paths.
- **MRT Route Query** is not an agent-side probe. It requires a separately operated MRT service, PostgreSQL, and ingestion; the hub only provides an optional authenticated proxy. Its Web entry remains hidden by default until that service is restored.

## Try

If you are in a hurry, just go straight to try our deployed instance at [here](https://ping2.sh), or [here](http://ping.dn42)(DN42). Which is ready to use, and doesn't require you to build or install anything.

Telegram Bot service is available via [@as4242421771_bot](http://t.me/as4242421771_bot).

## Build

Install the Go version declared by [`go.mod`](go.mod), plus OpenSSL, curl, and jq for the debug session below. Then build the binary:

```shell
git clone https://github.com/internetworklab/cloudping
cd cloudping
./buildversion.sh # generate version metadata when .git is available (optional)
go build -o bin/globalping ./cmd/globalping
```

Build metadata can also be injected without `.git` or a pre-generated `.version.txt`. Non-empty `-ldflags -X` values override the embedded metadata; empty values leave it unchanged:

```shell
go build -ldflags "\
-X 'github.com/internetworklab/cloudping/pkg/utils.BuildHEAD=0123456789abcdef' \
-X 'github.com/internetworklab/cloudping/pkg/utils.BuildTags=v0.5.0' \
-X 'github.com/internetworklab/cloudping/pkg/utils.BuildBranch=main' \
-X 'github.com/internetworklab/cloudping/pkg/utils.BuildDate=2026-12-15T14:00:00Z'" \
  -o bin/globalping ./cmd/globalping
```

The root Dockerfile passes the same values through build args. This works with source archives that contain neither `.git` nor `.version.txt`:

```shell
docker build \
  --build-arg BUILD_HEAD=0123456789abcdef \
  --build-arg BUILD_TAGS=v0.5.0 \
  --build-arg BUILD_BRANCH=main \
  --build-arg BUILD_DATE=2026-12-15T14:00:00Z \
  -t cloudping:local .
```

`BuildTags` / `BUILD_TAGS` accepts space-separated tags; the CLI displays only the first valid `vX.Y.Z` semver tag, or `Welcome to CloudPing!` when none exists.

The same `bin/globalping` binary runs the hub, agent, and access adapters; the hub serves the Web UI. To embed a usable Web frontend in `globalping hub`, build the Next.js static export before compiling Go:

```shell
./buildversion.sh
cd web
npm ci
npm run build
cd ..
go build -o bin/globalping ./cmd/globalping
```

Compiling with only `web/out/.gitkeep` is possible, but does not produce a usable embedded Web UI.

## Debugging: one hub, one agent, one IPInfo provider, and curl

This walkthrough uses **JWT-over-QUIC**: the agent verifies the hub's server TLS certificate and presents a JWT registration token. It does not use mutual TLS. The hub rejects unauthenticated requests but accepts valid visitor JWTs issued by its own `/api/login/as/visitor` handler.

The agent needs raw-socket privileges for ICMP/TCP probing. On platforms that return `EPERM`, run the agent with an appropriate, deliberately scoped privilege; do not expose its plaintext debug HTTP listener.

### 1. Prepare MMDB files, throwaway TLS material, and tokens

Download **GeoLite2-City.mmdb** and **GeoLite2-ASN.mmdb** from the [official MaxMind GeoLite2 page](https://dev.maxmind.com/geoip/geolite2-free-geolocation-data/) (account/license terms apply). Put both in `.debug/mmdb/`. The following commands create one self-signed server certificate, a random signing secret, and separate 24-hour agent/API tokens. No private CA is created; local clients use the explicit `--insecure` test switch. Production clients load the system CA store instead:

```shell
umask 077
export DEBUG_DIR="$PWD/.debug"
mkdir -p "$DEBUG_DIR/certs" "$DEBUG_DIR/mmdb"

# After downloading the two databases, verify that both are present.
ls "$DEBUG_DIR/mmdb/GeoLite2-City.mmdb" "$DEBUG_DIR/mmdb/GeoLite2-ASN.mmdb"

openssl rand -hex 32 > "$DEBUG_DIR/jwt-secret"
openssl req -x509 -newkey rsa:2048 -nodes -sha256 -days 30 \
  -keyout "$DEBUG_DIR/certs/peer-key.pem" \
  -out "$DEBUG_DIR/certs/peer.pem" \
  -subj '/CN=cloudping-hub.internal' \
  -addext 'basicConstraints=critical,CA:FALSE' \
  -addext 'keyUsage=critical,digitalSignature,keyEncipherment' \
  -addext 'extendedKeyUsage=serverAuth' \
  -addext 'subjectAltName=DNS:cloudping-hub.internal,DNS:localhost,IP:127.0.0.1'

JWT_SECRET="$(cat "$DEBUG_DIR/jwt-secret")" ./bin/globalping jwt sign \
  --subject=agent:demo-agent-1 --jwt-valid-ttl=24h \
  > "$DEBUG_DIR/agent.jwt"
JWT_SECRET="$(cat "$DEBUG_DIR/jwt-secret")" ./bin/globalping jwt sign \
  --subject=api:debug-client --jwt-valid-ttl=24h \
  > "$DEBUG_DIR/api.jwt"
```

`.debug/` is gitignored and contains secrets; delete it when the session is finished. Reissue the two tokens with the last two commands if they expire.

### 2. Start MongoDB and the hub

MongoDB is a required Hub startup dependency and must run as a replica set for Task transactions and change streams. Start the loopback-only, single-node test instance first (this is not a high-availability production topology), then run the Hub in the foreground:

```shell
./e2e/start-mongodb.sh
export DEBUG_DIR="$PWD/.debug"
export CLOUDPING_MONGODB_URI='mongodb://127.0.0.1:27018/?replicaSet=rs0&directConnection=true'
JWT_SECRET="$(cat "$DEBUG_DIR/jwt-secret")" ./bin/globalping hub \
  --public-http-listen-address=127.0.0.1:8084 \
  --jwt-quic-listen-address=127.0.0.1:18448 \
  --server-cert="$DEBUG_DIR/certs/peer.pem" \
  --server-cert-key="$DEBUG_DIR/certs/peer-key.pem" \
  --jwt-auth-secret-from-env=JWT_SECRET \
  --allow-anonymous=false \
  --reject-visitor=false \
  --min-pkt-interval=30ms \
  --max-pkt-timeout=3000ms \
  --maxmind-city-mmdb="$DEBUG_DIR/mmdb/GeoLite2-City.mmdb" \
  --maxmind-asn-mmdb="$DEBUG_DIR/mmdb/GeoLite2-ASN.mmdb" \
  --upstream-ip2loc-api-endpoint= \
  --upstream-ipregistry-apiendpoint=
```

### 3. Start one software IPInfo provider

Run this in a second terminal. No client certificate is needed for JWT-over-QUIC. External IPInfo endpoints are cleared so the registration token cannot be forwarded to their defaults; only local MaxMind is enabled. Provider credentials and MMDB files are no longer needed by the agent.

```shell
export DEBUG_DIR="$PWD/.debug"
JWT_TOKEN="$(cat "$DEBUG_DIR/agent.jwt")" ./bin/globalping ipinfo register \
  --quic-server-address=127.0.0.1:18448 \
  --server-name=cloudping-hub.internal \
  --insecure \
  --provider-name=auto \
  --maxmind-city-mmdb="$DEBUG_DIR/mmdb/GeoLite2-City.mmdb" \
  --maxmind-asn-mmdb="$DEBUG_DIR/mmdb/GeoLite2-ASN.mmdb" \
  --ipinfo-provider-search-order=maxmind \
  --ipregistry-api-endpoint= \
  --ip2location-api-endpoint= \
  --ipinfo-lite-api-endpoint= \
  --dn42-ip2location-api-endpoint=
```

The provider and CLI agents use empty ICE client configurations. A hub with a public UDPMux host candidate learns the actual peer address during ICE connectivity checks; CloudPing does not require a STUN/TURN server or distribute TURN credentials.

### 4. Start one agent

Run this in a third terminal:

```shell
export DEBUG_DIR="$PWD/.debug"
JWT_TOKEN="$(cat "$DEBUG_DIR/agent.jwt")" ./bin/globalping agent \
  --quic-server-address=127.0.0.1:18448 \
  --server-name=cloudping-hub.internal \
  --insecure \
  --node-name=demo-agent-1 \
  --country-code=US --city-name=Debug --asn=AS65001 --isp=Debug
```

### 5. Verify registration, query IPInfo, and run a Ping through the hub

Use a fourth terminal. `--source` must match the agent's `--node-name`. The CLI uses the persistent Task API and its current NDJSON subscription transport below; WebRTC-first remains the default.

```shell
export DEBUG_DIR="$PWD/.debug"
export API_JWT="$(cat "$DEBUG_DIR/api.jwt")"

curl -fsS -H "Authorization: Bearer $API_JWT" \
  http://127.0.0.1:8084/api/version
curl -fsS -H "Authorization: Bearer $API_JWT" \
  http://127.0.0.1:8084/api/v1/sources | jq .

# Wait until demo-agent-1 appears in .items with ping capability.
JWT_TOKEN="$API_JWT" ./bin/globalping ipinfo query \
  --hub-url=http://127.0.0.1:8084/api --provider=auto 1.1.1.1 | jq .

CLOUDPING_JWT_TOKEN="$API_JWT" ./bin/globalping cli \
  --hub-url=http://127.0.0.1:8084/api \
  ping --source=demo-agent-1 --transport=ndjson -c 3 \
  --interval=100ms --timeout=1500ms 127.0.0.1

# Exercise both local MMDB databases through the hub proxy.
curl -fsS -H "Authorization: Bearer $API_JWT" \
  'http://127.0.0.1:8084/api/proxy/maxmind?ip=1.1.1.1' | jq .
```

The agent does not expose a public or loopback probe HTTP endpoint. It registers over outbound QUIC, exchanges SDP on that control connection, and exchanges probe messages with the hub over a WebRTC DataChannel. The independent provider registers through the same control entry using `cloudping.ipinfo.v1`; the hub enriches returned probe events before streaming or persisting them. The CLI command above therefore exercises the complete hub ↔ agent backhaul rather than an agent-local debug server. To select WSS explicitly, use `--control-transport=wss --server-address=ws://127.0.0.1:8084/api/ws` on the agent/provider, or `--signaling-transport=wss` on the CLI.

The existing [`scripts/integration/run_integration_demo.sh`](scripts/integration/run_integration_demo.sh) provides a broader automated hub/agent/IPInfo-provider integration test. It has separate `jq`/`python3` prerequisites and expects both MMDB files at the repository root rather than under `.debug/mmdb/`.

## Screenshots

> Currently the UI is still rugged, but we are actively iterating it.

|              Traceroute               |              Ping Matrix               |             MRT Route Query Service             |
| :-----------------------------------: | :------------------------------------: | :---------------------------------------------: |
| ![Traceroute](docs/screenshots/1.png) | ![Ping matrix](docs/screenshots/2.png) | ![Use MRT Route Query](docs/screenshots/10.png) |

|                Telegram Bot — Traceroute                |       Telegram Bot — Task Output        |               Email — Traceroute                |
| :-----------------------------------------------------: | :-------------------------------: | :---------------------------------------------: |
| ![Traceroute from Telegram Bot](docs/screenshots/4.png) | ![Probe](docs/screenshots/5.jpeg) | ![Traceroute via Email](docs/screenshots/6.png) |

|             Email — Ping Matrix              |                Email — Help Reply                |          MCP Server Tools          |
| :------------------------------------------: | :----------------------------------------------: | :--------------------------------: |
| ![Ping matrix reply](docs/screenshots/7.png) | ![Help from email reply](docs/screenshots/8.png) | ![Use MCP](docs/screenshots/9.png) |

|            Traceroute Canvas Export             |     |     |
| :---------------------------------------------: | :-: | :-: |
| ![Traceroute in Canvas](docs/screenshots/3.png) |     |     |

## End-to-end acceptance

Run the self-contained MCP and Task acceptance suite:

```shell
go test -run MCP -count=1 ./e2e
```

`TestMCPFullAcceptance` exercises real JWT validation, the Hub MCP endpoint, all tools/resources, dynamic IPInfo enrichment, Probe DataChannels, explicit cancellation, and 513-event pagination. `TestMCPHubProcessAcceptance` is intentionally skipped without a Mongo URI. To run it together with the Mongo Store suite, use:

```shell
./e2e/run-mongodb.sh
```

The script starts an isolated temporary MongoDB replica set, builds and starts a real `globalping hub` subprocess for the process-level MCP test, and cleans up its process, database, and temporary files. See `e2e/README.md` for the complete coverage matrix and the boundary between mock measurements and production deployment validation.

## API Design

The legacy Hub `/ping` and `/conns` endpoints have been removed. Current clients use authenticated public `/api/v1` Source and persistent Task APIs:

| Endpoint | Purpose |
| -------- | ------- |
| `GET /api/v1/sources` | List visible measurement sources |
| `POST /api/v1/tasks` | Create a Task with a structured spec and `Idempotency-Key` |
| `GET /api/v1/tasks/{taskID}` | Read an owned Task |
| `POST /api/v1/tasks/{taskID}/cancel` | Explicitly cancel a Task |
| `GET /api/v1/tasks/{taskID}/events` | Read committed historical events |
| `GET /api/v1/tasks/{taskID}/events/stream` | Current NDJSON replay/follow stream |
| `GET /api/v1/tasks/{taskID}/keyframe` | Read a snapshot at an event watermark |

Task WebRTC subscriptions use Trickle ICE. CLI signaling uses QUIC by default with explicit WSS selection; browser signaling uses WebTransport first and WebSocket fallback inside a Dedicated Worker, while business events stay on `cloudping.task-events.v1`. Agent probe traffic always uses the `cloudping.backhaul.v1` WebRTC DataChannel, not an HTTP endpoint; see `docs/Backhaul-WebRTC数据面与动态Agent设计.md`.

For CLI Ping, Traceroute, and MTR, `-c 0` consistently means continuous execution until Ctrl-C; negative CLI counts are rejected. Ping retains its continuous default, while Traceroute and its `mtr` alias default to one round.

**Prometheus Metrics:**

Agents can expose Prometheus metrics by setting `--metrics-listen-address` (e.g. `:2112`). The metrics path defaults to `/metrics`.

```shell
curl localhost:2112/metrics
```

## MRT Query Service

The MRT Query Service provides BGP route lookup by streaming MRT (RFC6396, Multi-threaded Routing Toolkit Routing Information Export Format) data entries. Results are delivered as newline-delimited JSON (ndjson) streams, supporting queries by origin ASN, neighbor ASN, AS path segments, and IP/CIDR prefix.

For the data format specification and the reference implementation, see [internetworklab/mrtparse-stream](https://github.com/internetworklab/mrtparse-stream). The reference implementation uses [GoBGP](https://github.com/osrg/gobgp) to parse MRT files and [PostgreSQL](https://www.postgresql.org/) to store and index the resulting entries.

## Bot Interface

Currently, only Telegram Bot is supported.

| Command       | Description                                                                                                               | Example                           |
| ------------- | ------------------------------------------------------------------------------------------------------------------------- | --------------------------------- |
| `/ping`       | Run a bounded Ping Task and return one final plain-text result. Supports source selection and IPv4/IPv6 preference. | `/ping -c 3 example.com`     |
| `/traceroute` | Run a bounded Traceroute Task with hop and latency details.                                                            | `/traceroute -6 example.com` |
| `/list`       | List available Source DTOs.                                                                                              | `/list`                      |
| `/version`    | Show build version information as plain text.                                                                            | `/version`                   |

`/probe` and legacy interactive location buttons are retired; they return a migration hint instead of invoking the removed API.

For a self-hosted bot with separate Web, bot, and MCP public domains, see [`docker/profile-2/`](docker/profile-2/).

## Email Interface

Send email to [cli at ping2.sh](mailto:cli@ping2.sh) to interact with it. To display the help, send `--help` or `[subcommand] --help` (e.g. `traceroute --help`, no backtick).

| Command      | Description                                                                                                                               | Example                             |
| ------------ | ----------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------- |
| `list`       | List all available probe nodes with their network (ASN/ISP) and location information.                                                     | `list`                              |
| `ping`       | Run bounded Ping tasks from specified source nodes. Supports IPv4/IPv6 preference and ICMP/UDP selection.                                | `ping example.com`                  |
| `traceroute` | Traceroute to a destination from a specified source node with hop-by-hop latency details. Supports IPv4/IPv6 preference and packet count. | `traceroute -s lax1 -c example.com` |

## Connect to the MCP server

Use the Hub endpoint through the main Web hostname or its alternate MCP public hostname:

```text
https://YOUR_MCP_DOMAIN/api/mcp
https://YOUR_DOMAIN/api/mcp
```

Authentication is a Hub-accepted Bearer JWT; its subject becomes the Task owner. Self-hosted profile-2 setup generates `MCP_CLIENT_JWT_TOKEN` with the Hub signing key. Bot `/token` credentials use the separate Bot-only `MCP_JWT_SECRET`: they are not Hub MCP credentials, and the Hub signing secret must never be shared with the bot.

Example MCP server config on Warp.dev terminal's MCP server setting page:

```json
{
  "cloudping": {
    "headers": {
      "Authorization": "Bearer the_token_here"
    },
    "url": "https://YOUR_MCP_DOMAIN/api/mcp"
  }
}
```

The server supports only MCP protocol `2026-07-28`, using stateless Streamable HTTP and `server/discover`; the implementation uses `github.com/modelcontextprotocol/go-sdk` v1.9.1. Clients must support that version and transport.

Tools are `ping`, `traceroute`, `task-get`, `task-cancel`, and `ip-query`. Resources are `cloudping://sources`, `cloudping://ipinfo-providers`, and `cloudping://tasks/{taskID}`. IP queries use the Hub dynamic IPInfo provider registry. `task-get` accepts `after_stream_seq` and `limit` (up to 512); when `has_more` is true, pass `next_after_stream_seq` to retrieve the next page. Task resource URIs accept the same query parameters.

Ping and traceroute create bounded Tasks and wait for terminal state, with at most four sources, four Ping targets (traceroute has one target), and a 45-second overall wait. Timeout or internal failure explicitly cancels an unfinished Task. If `from` is omitted, zero visible capable sources is an error, exactly one is selected automatically, and multiple sources require an explicit `from`.

Stateless Streamable HTTP does not reliably propagate client disconnects or `notifications/cancelled` to a running tool handler. Automatic disconnect cancellation is not promised; call `task-cancel` to stop a Task early.

## Deployment

### Web (frontend)

All dynamic public routes are below `/api`: `/api/v1`, `/api/mcp`, `/api/ws`, `/api/wt`, `/api/login/*`, `/api/ip-query/*`, `/api/proxy/*`, `/api/version`, `/api/count`, and `/api/profile`. The static login page is `/login`. CLI, TUI, Bot, and IPInfo clients accept a Hub base URL at either the origin root or `/api`, but deployment examples use `/api` to make the actual public route explicit.

The Hub public listeners are configured independently:

| Flag | Transport | Behavior |
| --- | --- | --- |
| `--public-http-listen-address=host:port` | Plain HTTP over TCP | Existing public listener; empty disables it |
| `--public-https-listen-address=host:port` | HTTPS over TCP | Empty disables it |
| `--public-http3-listen-address=host:port` | HTTP/3 over QUIC/UDP | Empty disables it |

HTTPS/TCP and HTTP/3/UDP may use the same numeric port because they use different transports. Both TLS listeners share `--server-cert` and `--server-cert-key`; the Hub does not provide ACME certificate issuance. Ordinary H3 and `/api/wt` share the public H3 socket. Public HTTPS/H3 and control QUIC/WSS use validated atomic certificate snapshots with dynamic `GetCertificate`; PEM changes are polled by mtime/size every 30 seconds by default, invalid replacements retain the last valid certificate, and existing connections remain open. These public H3 sockets are separate from the Agent/Provider control QUIC listener and WebRTC UDP mux. Caddy/nginx must forward `/api` unchanged and disable buffering for NDJSON streams; when an edge cannot pass WebTransport, the browser uses WebSocket signaling without changing the RTC data plane.

The Web UI is built with Next.js and supports the following build-time environment variables:

| Variable                         | Description                                                  | Default (Example)                                                         |
| -------------------------------- | ------------------------------------------------------------ | ------------------------------------------------------------------------- |
| `NEXT_PUBLIC_API_ENDPOINT`       | API endpoint to use (prefix prepended to every request path) | `/api`                                                                    |
| `NEXT_PUBLIC_GITHUB_REPO`        | Link to the repository website                               | [internetworklab/cloudping](https://github.com/internetworklab/cloudping) |
| `NEXT_PUBLIC_REPO_OWNER`         | For display count of stargazers of the repo in the page      | `internetworklab`                                                         |
| `NEXT_PUBLIC_REPO_NAME`          | For display count of stargazers of the repo in the page      | `cloudping`                                                               |
| `NEXT_PUBLIC_SITE_NAME`          | WebUI title for self-hosted deployments                      | `CloudPing`                                                               |
| `NEXT_PUBLIC_DEFAULT_RESOLVER`   | Resolver to specify in every probe request send to backend   | `127.0.0.11:53`                                                           |
| `NEXT_PUBLIC_ENABLE_ROUTE_QUERY` | Show the Route Query task entry only when set to `true`      | `false`                                                                   |
| `NEXT_PUBLIC_WEBTRANSPORT_CERTIFICATE_HASHES` | Optional JSON certificate hashes for short-lived local test certificates only | Empty: use the browser/system trust store                               |
| `NEXT_PUBLIC_<NAME>_LOGIN_URL`   | URL of <NAME> OAuth login action                             | `/api/login/as/<name>/start`                                              |

These variables are evaluated at build time and embedded into the frontend bundle. Each nonempty `NEXT_PUBLIC_<NAME>_LOGIN_URL` enables the corresponding login button; an explicitly empty value hides it. Available variables include `NEXT_PUBLIC_GITHUB_LOGIN_URL`, `NEXT_PUBLIC_GOOGLE_LOGIN_URL`, `NEXT_PUBLIC_ENTRA_LOGIN_URL`, `NEXT_PUBLIC_IEDON_LOGIN_URL`, `NEXT_PUBLIC_KIOUBIT_LOGIN_URL`, and `NEXT_PUBLIC_VISITOR_LOGIN_URL`.

Profiles 1 and 2 enable GitHub as the only public third-party OAuth provider and set `NEXT_PUBLIC_VISITOR_LOGIN_URL=/api/login/as/visitor` to retain the visitor fallback. This does not allow unauthenticated requests: Hub Web/API and MCP still require a valid session/token outside the explicit login/static whitelist. The root Dockerfile exposes these values as build ARGs; when an ARG is not supplied, the existing `.env.prod` value is preserved.

### Docker Compose deployment profiles

The old monolithic deployment example has been replaced by four independent profiles. Every profile builds one CloudPing application image containing the Hub, embedded Web, and other command roles from the local source tree with `docker compose up --build`; none pulls a prebuilt CloudPing image from GHCR. The Caddy edge uses the upstream `caddy:2` image. Base images and package dependencies may still need network access during the first build.

| Profile                          | Components                                                                   | Required user inputs                                                    | Status                |
| -------------------------------- | ---------------------------------------------------------------------------- | ----------------------------------------------------------------------- | --------------------- |
| [`profile-0`](docker/profile-0/) | 1 hub + 1 agent + 1 scalable IPInfo provider; curl client; MaxMind MMDB     | MMDB files from MaxMind                                                 | Available             |
| [`profile-1`](docker/profile-1/) | profile-0 + Hub-hosted embedded Web/SSO + Caddy HTTPS                       | Public Web domain and GitHub OAuth App credentials                      | Available             |
| [`profile-2`](docker/profile-2/) | profile-1 + 1 TUI + Hub-hosted MCP + 1 Telegram bot                          | Web, bot, and MCP domains; GitHub OAuth credentials; Telegram bot token | Available             |
| [`profile-3`](docker/profile-3/) | profile-2 + Route Query + Cloudflare Email Routing/Worker integration points | External MRT and Cloudflare resources are not supplied                  | **Unavailable draft** |

Profiles 1 and 2 use GitHub as the only public third-party OAuth provider and retain `/api/login/as/visitor` as a visitor-login fallback. Unauthenticated requests remain disabled outside the login/static whitelist. Profile-2 does **not** require Cloudflare Email Routing, a Worker, or any other email-gateway configuration; its loopback TUI `/cli` and `/mail` endpoints remain available for local command-line/HTTP debugging.

In profile-2, `MCP_DOMAIN` is an alternate reverse-proxy hostname for the Hub, not a separate MCP service. Both the main and MCP hostnames use `/api/mcp`; the dedicated MCP hostname exposes no other route. The Bot token-signing secret remains separate from the Hub signing secret.

All profiles use JWT-over-QUIC rather than mTLS for their local agent and IPInfo provider. Follow the selected profile's README to prepare MMDB files, generate throwaway TLS material and 30-day tokens, build local images, and run smoke tests. Scale enrichment independently with `docker compose up --scale ipinfo=3` after the initial build; provider instance names are generated automatically and the hub balances queries across connected instances. These are single-host starting points, not production security baselines: review target ranges, authorization, rate limits, secret rotation, and public ingress before exposing them. Production agents should run at the networks and locations they are meant to measure.

## Join Agent

To run your cloudping agent and join our cluster, prepare three files:

docker-compose.yaml:

```
networks:
  globalping:
    name: globalping
    enable_ipv6: false
    ipam:
      driver: default
      config:
        - subnet: "${SUBNET_OVERRIDE}"
services:
  agent:
    container_name: globalping-agent
    pull_policy: always
    image: ghcr.io/internetworklab/cloudping:${VERSION}
    working_dir: /app/globalping
    networks:
      - globalping
    volumes:
      - "./.env.inside:/app/globalping/.env:ro" # Contains only the agent registration JWT; IPInfo credentials belong to the provider deployment.
    command:
      - "/usr/local/bin/globalping"
      - "agent"
      - "--node-name=${NODE_NAME}"
      - "--exact-location-lat-lon=${EXACT_LOCATION_LAT_LON}"
      - "--country-code=${ALPHA2}"
      - "--city-name=${CITY}"
      - "--asn=${ASN}"
      - "--isp=${ISP}"
      - "--dn42-asn=${DN42_ASN}"
      - "--dn42-isp=${DN42_ISP}"
    mem_limit: 256m
```

.env:

```
NODE_NAME=nickname-nue1
SUBNET_OVERRIDE=192.168.253.0/30
EXACT_LOCATION_LAT_LON=48.1952,16.3503
VERSION=latest
ALPHA2=DE
CITY=Nuremberg
ASN=AS197540
ISP=netcup GmbH
DN42_ASN=AS4242421234
DN42_ISP=YOUR-DN42-AS
```

Just don't forget to replace the informations in `.env` with that of yours, such as node name (node name must not be conflict with current node names), locations and ASNs.

.env.inside:

```
JWT_TOKEN=<jwt_token>
```

Use a registration JWT accepted by the target Hub, issued by its operator with `globalping jwt sign` or the deployment's secret-management flow. Do not use the Bot `/token` output: that token belongs to a separate Bot-only signing domain and is not a Hub registration credential.

## Credits

Thanks the following GeoIP datasources, in no particular order:

- [IP2Location](https://www.ip2location.io/)
- [MaxMind](https://github.com/P3TERX/GeoLite.mmdb)
- [IPRegistry.co](https://ipregistry.co)
- [dn42-geoip](https://github.com/Xe-iu/dn42-geoip)

## Todos

- introduce text-based cross-session AI memories (like [personal-site](https://github.com/cmpxchg16b-nop/personal-site)), and design-doc (like personal-site)
- improve planar worldmap to allow infinite panning and infinite zooming
- add 3d globe / 2d plannar worldmap toggle
- add dnssec switch toggle
- add supportness of more dns query types, e.g.: NAPTR
