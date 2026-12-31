# CloudPing profile-0: local MongoDB + hub + agent + IPInfo provider

This profile starts exactly four containers on one Docker host:

- one MongoDB single-node replica set, required by the Hub for persistent Tasks and change streams;
- one `globalping hub`, with its HTTP API published only on host loopback;
- one `globalping agent`, registered to the hub with **JWT-over-QUIC** and responsible only for raw probes;
- one scalable `globalping ipinfo register` provider, using local MaxMind MMDB lookups and performing enrichment through the hub.

There is no public Caddy Web edge, TUI, Telegram bot, mTLS agent registration, or external IPInfo API. The Hub serves its embedded Web and API on loopback, including the MCP 2026-07-28 endpoint at `/api/mcp`; no separate Web or MCP command, process, or container exists. The root CloudPing image is built locally by Compose in the `hub` service and reused by `agent` and `ipinfo`.

## Prerequisites

- Docker with the Compose plugin, OpenSSL, `curl`, and `jq`.
- Docker must be able to download build base images and package dependencies.
- ICMP/TCP probing requires raw-socket access. The agent receives only the Docker `NET_RAW` capability in addition to the image defaults.

## 1. Prepare MaxMind MMDB files

Download **GeoLite2 City** and **GeoLite2 ASN** from MaxMind's official GeoLite2 page (account/license terms apply):

<https://dev.maxmind.com/geoip/geolite2-free-geolocation-data/>

Place both files at these exact paths before running setup:

```text
mmdb/GeoLite2-City.mmdb
mmdb/GeoLite2-ASN.mmdb
```

Both databases are required, and both hub (for the explicit MaxMind proxy) and `ipinfo` (for probe enrichment) mount `./mmdb` read-only at `/mmdb`. The agent no longer mounts or reads them. The adapter also requires both files to be in the same directory.

## 2. Configure secrets and node metadata

```bash
cp .env.example .env
chmod 600 .env
```

Edit `.env` and set the node name and advertised location/ASN metadata. The sample location is descriptive metadata; it does not move the measurement to another network or city.

Leave `JWT_SECRET`, `AGENT_JWT_TOKEN`, and `API_JWT_TOKEN` empty for the first run. `setup.sh` preserves a nonempty existing `JWT_SECRET`; otherwise it generates 32 random bytes in hex form. It then signs separate agent and API tokens, each valid for 30 days.

The `.env` file contains powerful credentials. Do not commit it, print it, or copy it to an untrusted agent.

## 3. Initialize certificates, build the root image, and sign tokens

```bash
./setup.sh
```

Setup performs the following without printing secrets:

1. checks the `.env` and both MMDB files;
2. creates only `certs/peer.pem` and `certs/peer-key.pem` as a self-signed local test certificate when none exist; no private CA is created;
3. uses a temporary OpenSSL CA key and issues a server-only certificate for `cloudping-hub.internal`, `hub`, `localhost`, and `127.0.0.1`;
4. runs `docker compose build hub`;
5. uses the built local image to sign fresh 30-day agent and API tokens and atomically updates `.env` with mode `0600`.

The certificate has `extendedKeyUsage=serverAuth`, not `clientAuth`. This is **server TLS plus agent JWT**, not mutual TLS. The hub mounts only `peer.pem` and `peer-key.pem`; local agent/provider containers use the explicit `--insecure` test switch and never receive the hub private key or JWT signing secret. Production deployments use the system CA store and do not enable this switch.

A partial certificate set is rejected rather than overwritten. Existing complete certificates are reused.

## 4. Start

```bash
docker compose up --build -d
docker compose ps
```

Only the hub service has a `build:` section. The three CloudPing services use `cloudping-profile-0-root:local` with `pull_policy: never`, so Compose does not pull a CloudPing image from GHCR or another registry. MongoDB uses `mongo:8.0` and persists its data in `mongodb-data`. The Hub waits for the MongoDB health check, which initializes and verifies the `rs0` single-node replica set. The hub HTTP port defaults to `127.0.0.1:8082`; change `HUB_HTTP_PORT` in `.env` if needed. The hub listens for agent QUIC registration on container port `18448/udp`, and the agent connects to `hub:18448` over the private Compose network. No host MongoDB or QUIC port is required for this same-host profile.

## 5. Smoke test

Load the generated API token into the current shell without printing it:

```bash
set -a
. ./.env
set +a

HUB_API="http://127.0.0.1:${HUB_HTTP_PORT:-8082}/api"

curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "${HUB_API}/version"

curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "${HUB_API}/v1/sources" | jq .
```

Wait until `.items` contains the configured `NODE_NAME` with `ping` capability. Verify the independently registered provider through the same Hub query path used for enrichment, then run an ICMP Ping through the persistent Task API. `--source` must equal the configured `NODE_NAME`:

```bash
docker compose exec -T ipinfo /usr/local/bin/globalping ipinfo query \
  --hub-url=http://hub:8082/api --provider=auto 1.1.1.1 | jq .

docker compose exec -T \
  -e CLOUDPING_JWT_TOKEN="${API_JWT_TOKEN}" \
  agent /usr/local/bin/globalping cli --hub-url=http://hub:8082/api \
  ping --source="${NODE_NAME}" --transport=ndjson -c 3 \
  --interval=100ms --timeout=1500ms 127.0.0.1
```

The CLI reads the current `/api/v1` NDJSON event stream and renders a human-readable summary. The removed legacy `/ping` and `/conns` endpoints are intentionally absent.

Verify both local MMDB databases through the authenticated hub proxy:

```bash
curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "${HUB_API}/proxy/maxmind?ip=1.1.1.1" | jq .
```

Useful diagnostics:

```bash
docker compose logs --tail=100 hub
docker compose logs --tail=100 agent
docker compose logs --tail=100 ipinfo
```

## Renew tokens

Tokens expire 30 days after each setup run. To renew both without changing an existing `JWT_SECRET`:

```bash
./setup.sh
docker compose up -d --no-deps --force-recreate agent ipinfo
```

The agent and provider must be recreated to read their new token. Use the new `API_JWT_TOKEN` for subsequent host requests and the smoke-test CLI. Because JWT validation is stateless, old unexpired tokens are not revoked merely by issuing replacements.

## Security boundaries

- Hub API access requires a valid token (`--allow-anonymous=false`). The API is published only on host loopback in this profile.
- The agent has `NET_RAW` and no target CIDR/domain restrictions. It can probe addresses reachable from its container, including private or link-local destinations. Keep the API private and add deliberate `--respond-range` / `--domain-respond-range` rules before reusing this configuration in a less trusted environment.
- Agent IPInfo providers are local MaxMind only. External IPRegistry, IP2Location, IPInfo Lite, and DN42 endpoints are explicitly empty, preventing accidental API-token forwarding to those default services.
- `API_JWT_TOKEN` is absent from container specifications; the documented smoke test injects it only into the short-lived CLI process. `AGENT_JWT_TOKEN` is injected only into the agent and provider. `JWT_SECRET` is injected only into the hub.
- MongoDB has no host port and no authentication in this loopback-only demonstration. Its Compose network is a trust boundary, not a production security baseline; add authentication, authorization, backup, and a suitable replica-set topology before using this pattern in an untrusted environment.
- `pull_policy: never` applies to the locally built CloudPing application image. It does **not** make builds offline: the root Dockerfile still needs its Node/Golang/Debian base images, npm modules, Go modules, and Debian packages. Those base/build dependencies may be downloaded from their upstream registries.
