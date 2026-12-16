# CloudPing

[![Build](https://github.com/internetworklab/cloudping/actions/workflows/build.yml/badge.svg)](https://github.com/internetworklab/cloudping/actions/workflows/build.yml)

CloudPing is a web-based ping and traceroute tool that provides an easy-to-use interface, giving users an intuitive view of network information such as how IP packets are routed and what the round-trip latency looks like. We believe that making these network tracing and diagnostic capabilities available via the cloud is a great idea — hence the name "CloudPing".

![main screenshot](docs/screenshots/screenshot_main.png)

## Features

- Ping, Traceroute (UDP flavor or ICMP flavor)
- TCP Ping
- DNS Probe (UDP, TCP, RFC7858 DoT, RFC8484 DoH)
- HTTP Probe (HTTP/1.1, HTTP/2 and HTTP/3)
- DN42 Dual Stack support, Internet support
- Displaying IP information of many aspects, like ASN, Org name, City, Country, and probably Lat Lon
- QUIC for hub-agent communication support and NAT-traversal
- JWT authentication with multi-provider SSO login (GitHub, Google, Microsoft Entra ID, iEdon/Kioubit OIDC, and guest/visitor)
- Telegram Bot (Currently supporting: `/ping`, `/traceroute`, and `/probe`)
- Email Interface (Interact via Email)
- MCP Server (StreamableHTTP + JWT)
- Multiple GeoIP/IPInfo provider support: IPInfo.io, IP2Location.io, IPRegistry.co, and MaxMind MMDB
- BGP Route Lookup via MRT data
- Prometheus Metrics

## Architecture

CloudPing separates access adapters, the hub, remote agents, and independent data services:

```text
Browser → Caddy → Web auth gateway → embedded Next.js static assets
                  └→ /api/* → hub (HTTP NDJSON, unbuffered)

Telegram → bot ────────────────┐
curl / MCP client → MCP ───────┤
HTTP CLI client → TUI /cli ────┼→ hub → JWT/mTLS QUIC or mTLS WebSocket → agents
Email Routing → Email Worker ──┤         (Ping, Traceroute, TCP, DNS, HTTP)
                     ↓         │
                  TUI /mail ───┘

hub → optional /proxy/mrt → independent MRT HTTP service → PostgreSQL + ingest
hub → dynamic IPInfo providers → configured upstreams or local MaxMind City/ASN MMDB
```

- The **hub** maintains the agent registry, authenticates API requests, and routes measurements. Agent registration supports JWT-over-QUIC, mTLS-over-QUIC, and a compatibility mTLS WebSocket path. Agents emit only raw probe observations; the hub performs best-effort rDNS/IPInfo enrichment with a configurable per-event budget (default `1s`).
- **IPInfo providers** are independent software components registered with `globalping ipinfo register`. They use the same WSS/QUIC control entries and a dedicated `cloudping.ipinfo.v1` WebRTC DataChannel. Multiple instances can share one logical provider name; the hub distributes queries across connected instances using stable rendezvous hashing. See `docs/Hub-IPInfo注入与动态Provider设计.md`.
- The **Web gateway** is distinct from the hub: it handles GitHub/other configured SSO and visitor sessions, while the hub independently validates the resulting JWT. Browser probe results use HTTP NDJSON streams, not WebSocket.
- **TUI** provides `/cli` and `/mail`. CloudPing does not run an SMTP/IMAP server; the optional email chain is Cloudflare Email Routing → `workers/email` → TUI `/mail` → hub.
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

The same `bin/globalping` binary runs the hub, agent, Web gateway, and access adapters. To embed a usable Web frontend in `globalping web`, build the Next.js static export before compiling Go:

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

This walkthrough uses **JWT-over-QUIC**: the agent verifies the hub's server TLS certificate and presents a JWT registration token. It does not use mutual TLS. The hub rejects unauthenticated requests but accepts valid visitor JWTs when they are issued by a Web gateway.

The agent needs raw-socket privileges for ICMP/TCP probing. On platforms that return `EPERM`, run the agent with an appropriate, deliberately scoped privilege; do not expose its plaintext debug HTTP listener.

### 1. Prepare MMDB files, throwaway TLS material, and tokens

Download **GeoLite2-City.mmdb** and **GeoLite2-ASN.mmdb** from the [official MaxMind GeoLite2 page](https://dev.maxmind.com/geoip/geolite2-free-geolocation-data/) (account/license terms apply). Put both in `.debug/mmdb/`. The following commands create a private CA, a server-auth-only certificate, a random signing secret, and separate 24-hour agent/API tokens:

```shell
umask 077
export DEBUG_DIR="$PWD/.debug"
mkdir -p "$DEBUG_DIR/certs" "$DEBUG_DIR/mmdb"

# After downloading the two databases, verify that both are present.
ls "$DEBUG_DIR/mmdb/GeoLite2-City.mmdb" "$DEBUG_DIR/mmdb/GeoLite2-ASN.mmdb"

openssl rand -hex 32 > "$DEBUG_DIR/jwt-secret"
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 \
  -out "$DEBUG_DIR/certs/ca-key.pem"
openssl req -x509 -new -sha256 -days 30 \
  -key "$DEBUG_DIR/certs/ca-key.pem" \
  -subj '/CN=cloudping-debug-ca' \
  -addext 'basicConstraints=critical,CA:TRUE' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign' \
  -out "$DEBUG_DIR/certs/ca.pem"
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 \
  -out "$DEBUG_DIR/certs/peer-key.pem"
openssl req -new -sha256 \
  -key "$DEBUG_DIR/certs/peer-key.pem" \
  -subj '/CN=cloudping-hub.internal' \
  -out "$DEBUG_DIR/certs/peer.csr"
cat > "$DEBUG_DIR/certs/peer-ext.cnf" <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:cloudping-hub.internal,DNS:localhost,IP:127.0.0.1
EOF
openssl x509 -req -sha256 -days 30 \
  -in "$DEBUG_DIR/certs/peer.csr" \
  -CA "$DEBUG_DIR/certs/ca.pem" \
  -CAkey "$DEBUG_DIR/certs/ca-key.pem" \
  -CAcreateserial \
  -extfile "$DEBUG_DIR/certs/peer-ext.cnf" \
  -out "$DEBUG_DIR/certs/peer.pem"

JWT_SECRET="$(cat "$DEBUG_DIR/jwt-secret")" ./bin/globalping jwt sign \
  --subject=agent:demo-agent-1 --jwt-valid-ttl=24h \
  > "$DEBUG_DIR/agent.jwt"
JWT_SECRET="$(cat "$DEBUG_DIR/jwt-secret")" ./bin/globalping jwt sign \
  --subject=api:debug-client --jwt-valid-ttl=24h \
  > "$DEBUG_DIR/api.jwt"
```

`.debug/` is gitignored and contains secrets; delete it when the session is finished. Reissue the two tokens with the last two commands if they expire.

### 2. Start the hub

Run this in the first terminal and leave it in the foreground:

```shell
export DEBUG_DIR="$PWD/.debug"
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
  --peer-ca="$DEBUG_DIR/certs/ca.pem" \
  --provider-name=auto \
  --maxmind-city-mmdb="$DEBUG_DIR/mmdb/GeoLite2-City.mmdb" \
  --maxmind-asn-mmdb="$DEBUG_DIR/mmdb/GeoLite2-ASN.mmdb" \
  --ipinfo-provider-search-order=maxmind \
  --ipregistry-api-endpoint= \
  --ip2location-api-endpoint= \
  --ipinfo-lite-api-endpoint= \
  --dn42-ip2location-api-endpoint=
```

When MongoDB-backed client ICE configuration is available, also set `--hub-url=http://127.0.0.1:8084` (or the deployment's Hub URL). The provider then fetches the same client-side ICE servers used by CLI agents; the hub continues using its separate server-side ICE configuration.

### 4. Start one agent

Run this in a third terminal:

```shell
export DEBUG_DIR="$PWD/.debug"
JWT_TOKEN="$(cat "$DEBUG_DIR/agent.jwt")" ./bin/globalping agent \
  --quic-server-address=127.0.0.1:18448 \
  --server-name=cloudping-hub.internal \
  --peer-ca="$DEBUG_DIR/certs/ca.pem" \
  --node-name=demo-agent-1 \
  --country-code=US --city-name=Debug --asn=AS65001 --isp=Debug
```

### 5. Verify registration, query IPInfo, and stream a Ping through the hub

Use a fourth terminal. `from` must match the agent's `--node-name`; `targets` is comma-separated for multiple targets. The response is incrementally flushed NDJSON, not WebSocket.

```shell
export DEBUG_DIR="$PWD/.debug"
export API_JWT="$(cat "$DEBUG_DIR/api.jwt")"

curl -fsS -H "Authorization: Bearer $API_JWT" \
  http://127.0.0.1:8084/version
curl -fsS -H "Authorization: Bearer $API_JWT" \
  http://127.0.0.1:8084/conns | jq .

# Wait until demo-agent-1 appears with "authentication": "jwt".
JWT_TOKEN="$API_JWT" ./bin/globalping ipinfo query \
  --hub-url=http://127.0.0.1:8084 --provider=auto 1.1.1.1 | jq .

curl -sS -N -G \
  -H "Authorization: Bearer $API_JWT" \
  http://127.0.0.1:8084/ping \
  --data-urlencode 'from=demo-agent-1' \
  --data-urlencode 'targets=127.0.0.1' \
  --data-urlencode 'l4PacketType=icmp' \
  --data-urlencode 'count=3' \
  --data-urlencode 'intervalMs=100' \
  --data-urlencode 'pktTimeoutMs=1500'

# Exercise both local MMDB databases through the hub proxy.
curl -fsS -H "Authorization: Bearer $API_JWT" \
  'http://127.0.0.1:8084/proxy/maxmind?ip=1.1.1.1' | jq .
```

The agent does not expose a public or loopback probe HTTP endpoint. It registers over outbound QUIC, exchanges SDP on that control connection, and exchanges probe messages with the hub over a WebRTC DataChannel. The independent provider registers through the same control entry using `cloudping.ipinfo.v1`; the hub enriches returned probe events before streaming or persisting them. The curl request above therefore exercises the complete hub ↔ agent backhaul rather than an agent-local debug server.

The existing [`scripts/integration/run_integration_demo.sh`](scripts/integration/run_integration_demo.sh) provides a broader automated hub/agent/IPInfo-provider integration test. It has separate `jq`/`python3` prerequisites and expects both MMDB files at the repository root rather than under `.debug/mmdb/`.

## Screenshots

> Currently the UI is still rugged, but we are actively iterating it.

|              Traceroute               |              Ping Matrix               |             MRT Route Query Service             |
| :-----------------------------------: | :------------------------------------: | :---------------------------------------------: |
| ![Traceroute](docs/screenshots/1.png) | ![Ping matrix](docs/screenshots/2.png) | ![Use MRT Route Query](docs/screenshots/10.png) |

|                Telegram Bot — Traceroute                |       Telegram Bot — Probe        |               Email — Traceroute                |
| :-----------------------------------------------------: | :-------------------------------: | :---------------------------------------------: |
| ![Traceroute from Telegram Bot](docs/screenshots/4.png) | ![Probe](docs/screenshots/5.jpeg) | ![Traceroute via Email](docs/screenshots/6.png) |

|             Email — Ping Matrix              |                Email — Help Reply                |          MCP Server Tools          |
| :------------------------------------------: | :----------------------------------------------: | :--------------------------------: |
| ![Ping matrix reply](docs/screenshots/7.png) | ![Help from email reply](docs/screenshots/8.png) | ![Use MCP](docs/screenshots/9.png) |

|            Traceroute Canvas Export             |     |     |
| :---------------------------------------------: | :-: | :-: |
| ![Traceroute in Canvas](docs/screenshots/3.png) |     |     |

## API Design

### Endpoints Overview

| Component | Endpoint | Method | Target Parameter | Targets Supported |
| --------- | -------- | ------ | ---------------- | ----------------- |
| Hub       | `/ping`  | GET    | `targets`        | Multiple (comma-separated) |

Port numbers are configured via command-line arguments. Agent probe traffic uses the `cloudping.backhaul.v1` WebRTC DataChannel, not an HTTP endpoint; see `docs/Backhaul-WebRTC数据面与动态Agent设计.md`.

### Request Format

Parameters are encoded as URL search params. For available parameters and their effects, see:

- [pkg/pinger/request.go](pkg/pinger/request.go) - Supported parameters
- [pkg/pinger/ping.go](pkg/pinger/ping.go) - Parameter effects

**Example (curl):**

Bring up the debug hub, agent, and IPInfo provider as described in [Debugging](#debugging-one-hub-one-agent-one-ipinfo-provider-and-curl). The hub example uses the generated API token and the agent's registered node name.

```shell
# Hub (requires from=<registered node-name> and authentication)
curl -sS -N -G -H "Authorization: Bearer $API_JWT" \
  http://127.0.0.1:8084/ping \
  --data-urlencode from=demo-agent-1 \
  --data-urlencode targets=127.0.0.1 --data-urlencode count=1
```

> Note: `--url-query` is curl syntax sugar for encoding URL search params.

**Prometheus Metrics:**

Agents can expose Prometheus metrics by setting `--metrics-listen-address` (e.g. `:2112`). The metrics path defaults to `/metrics`.

```shell
# Agent (requires --metrics-listen-address to be set when launching the agent)
curl localhost:2112/metrics
```

### Response Format

Both endpoints return a stream of JSON lines. Use line feed (`\n`) as the delimiter.

### Developer Note

These APIs are intended for developers only. End users should use the Web UI.

## MRT Query Service

The MRT Query Service provides BGP route lookup by streaming MRT (RFC6396, Multi-threaded Routing Toolkit Routing Information Export Format) data entries. Results are delivered as newline-delimited JSON (ndjson) streams, supporting queries by origin ASN, neighbor ASN, AS path segments, and IP/CIDR prefix.

For the data format specification and the reference implementation, see [internetworklab/mrtparse-stream](https://github.com/internetworklab/mrtparse-stream). The reference implementation uses [GoBGP](https://github.com/osrg/gobgp) to parse MRT files and [PostgreSQL](https://www.postgresql.org/) to store and index the resulting entries.

## Bot Interface

Currently, only Telegram Bot is supported.

| Command       | Description                                                                                                               | Example                           |
| ------------- | ------------------------------------------------------------------------------------------------------------------------- | --------------------------------- |
| `/ping`       | Ping a destination with real-time streaming statistics. Supports IPv4/IPv6 preference and interactive location switching. | `/ping -c 3 example.com`          |
| `/traceroute` | Traceroute to a destination with hop-by-hop peer and latency details. Supports IPv4/IPv6 preference and packet count.     | `/traceroute -6 example.com`      |
| `/probe`      | Probe a CIDR subnet and generate a bitmap visualization. Requires a source node.                                          | `/probe -s us-lax1 172.23.0.0/24` |
| `/list`       | List all available probe nodes with their network (ASN/ISP) and location information.                                     | `/list`                           |
| `/version`    | Show build version information as a JSON payload.                                                                         | `/version`                        |

For a self-hosted bot with separate Web, bot, and MCP public domains, see [`docker/profile-2/`](docker/profile-2/).

## Email Interface

Send email to [cli at ping2.sh](mailto:cli@ping2.sh) to interact with it. To display the help, send `--help` or `[subcommand] --help` (e.g. `traceroute --help`, no backtick).

| Command      | Description                                                                                                                               | Example                             |
| ------------ | ----------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------- |
| `list`       | List all available probe nodes with their network (ASN/ISP) and location information.                                                     | `list`                              |
| `ping`       | Ping one or more destinations from specified source nodes. Supports IPv4/IPv6 preference and protocol selection (ICMP/UDP/TCP).           | `ping example.com`                  |
| `traceroute` | Traceroute to a destination from a specified source node with hop-by-hop latency details. Supports IPv4/IPv6 preference and packet count. | `traceroute -s lax1 -c example.com` |

## Connect to the MCP server

First, grab a JWT token by sending a `/token` command to the bot [@as4242421771_bot](http://t.me/as4242421771_bot).

Our MCP server: `https://mcp.ping2.sh/mcp` .

Authentication: JWT.

Example MCP server config on Warp.dev terminal's MCP server setting page:

```json
{
  "cloudping": {
    "headers": {
      "Authorization": "bearer the_token_here"
    },
    "url": "https://mcp.ping2.sh/mcp"
  }
}
```

And the MCP client have to be able to use StreamableHTTP as transport.

## Deployment

### Web (frontend)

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
| `NEXT_PUBLIC_<NAME>_LOGIN_URL`   | URL of <NAME> oauth login page                               | `/login/as/<name>/start`                                                  |

These variables are evaluated at build time and embedded into the frontend bundle. Each nonempty `NEXT_PUBLIC_<NAME>_LOGIN_URL` enables the corresponding login button; an explicitly empty value hides it. Available variables include `NEXT_PUBLIC_GITHUB_LOGIN_URL`, `NEXT_PUBLIC_GOOGLE_LOGIN_URL`, `NEXT_PUBLIC_ENTRA_LOGIN_URL`, `NEXT_PUBLIC_IEDON_LOGIN_URL`, `NEXT_PUBLIC_KIOUBIT_LOGIN_URL`, and `NEXT_PUBLIC_VISITOR_LOGIN_URL`.

Profiles 1 and 2 enable GitHub as the only public third-party OAuth provider and set `NEXT_PUBLIC_VISITOR_LOGIN_URL=/login/as/visitor` to retain the visitor fallback. This does not allow unauthenticated requests: hub, gateway, and MCP still require a valid session/token. The root and Web Dockerfiles expose these values as build ARGs; when an ARG is not supplied, the existing `.env.prod` value is preserved.

### Docker Compose deployment profiles

The old monolithic deployment example has been replaced by four independent profiles. Every profile builds its CloudPing and Web application images from the local source tree with `docker compose up --build`; none pulls a prebuilt CloudPing image from GHCR. Base images and package dependencies may still need network access during the first build.

| Profile                          | Components                                                                   | Required user inputs                                                    | Status                |
| -------------------------------- | ---------------------------------------------------------------------------- | ----------------------------------------------------------------------- | --------------------- |
| [`profile-0`](docker/profile-0/) | 1 hub + 1 agent + 1 scalable IPInfo provider; curl client; MaxMind MMDB     | MMDB files from MaxMind                                                 | Available             |
| [`profile-1`](docker/profile-1/) | profile-0 + embedded-Web auth gateway + Caddy HTTPS                          | Public Web domain and GitHub OAuth App credentials                      | Available             |
| [`profile-2`](docker/profile-2/) | profile-1 + 1 TUI + 1 MCP + 1 Telegram bot                                   | Web, bot, and MCP domains; GitHub OAuth credentials; Telegram bot token | Available             |
| [`profile-3`](docker/profile-3/) | profile-2 + Route Query + Cloudflare Email Routing/Worker integration points | External MRT and Cloudflare resources are not supplied                  | **Unavailable draft** |

Profiles 1 and 2 use GitHub as the only public third-party OAuth provider and retain `/login/as/visitor` as an authenticated visitor fallback. Unauthenticated requests remain disabled. Profile-2 does **not** require Cloudflare Email Routing, a Worker, or any other email-gateway configuration; its loopback TUI `/cli` and `/mail` endpoints remain available for local command-line/HTTP debugging.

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

Grab the JWT token from bot [@as4242421771_bot](http://t.me/as4242421771_bot), with command `/token`.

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
