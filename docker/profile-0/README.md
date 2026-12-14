# CloudPing profile-0: local hub + agent + curl

This profile starts exactly two containers on one Docker host:

- one `globalping hub`, with its HTTP API published only on host loopback;
- one `globalping agent`, registered to the hub with **JWT-over-QUIC** and local MaxMind MMDB lookups.

There is no Web, Caddy, TUI, MCP, Telegram bot, mTLS agent registration, or external IPInfo provider. The root CloudPing image is built locally by Compose in the `hub` service and reused by `agent`.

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

Both databases are required, and both hub and agent mount `./mmdb` read-only at `/mmdb`. The adapter also requires both files to be in the same directory.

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
2. creates `certs/ca.pem`, `certs/peer.pem`, and `certs/peer-key.pem` when none exist;
3. uses a temporary OpenSSL CA key and issues a server-only certificate for `cloudping-hub.internal`, `hub`, `localhost`, and `127.0.0.1`;
4. runs `docker compose build hub`;
5. uses the built local image to sign fresh 30-day agent and API tokens and atomically updates `.env` with mode `0600`.

The certificate has `extendedKeyUsage=serverAuth`, not `clientAuth`. This is **server TLS plus agent JWT**, not mutual TLS. The hub mounts only `peer.pem` and `peer-key.pem`; the agent mounts only `ca.pem` and never receives the hub private key or JWT signing secret.

A partial certificate set is rejected rather than overwritten. Existing complete certificates are reused.

## 4. Start

```bash
docker compose up --build -d
docker compose ps
```

Only the hub service has a `build:` section. Both application services use `cloudping-profile-0-root:local` with `pull_policy: never`, so Compose does not pull a CloudPing image from GHCR or another registry. The hub HTTP port defaults to `127.0.0.1:8082`; change `HUB_HTTP_PORT` in `.env` if needed. The hub listens for agent QUIC registration on container port `18448/udp`, and the agent connects to `hub:18448` over the private Compose network. No host QUIC port is required for this same-host profile.

## 5. Smoke test

Load the generated API token into the current shell without printing it:

```bash
set -a
. ./.env
set +a

HUB_API="http://127.0.0.1:${HUB_HTTP_PORT:-8082}"

curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "${HUB_API}/version"

curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "${HUB_API}/conns" | jq .
```

Wait until `/conns` contains `NODE_NAME` with `"authentication":"jwt"`, then send an ICMP Ping. `from` must equal the configured `NODE_NAME`:

```bash
curl -sS -N -G \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "${HUB_API}/ping" \
  --data-urlencode "from=${NODE_NAME}" \
  --data-urlencode "targets=127.0.0.1" \
  --data-urlencode "l4PacketType=icmp" \
  --data-urlencode "count=3" \
  --data-urlencode "intervalMs=100" \
  --data-urlencode "pktTimeoutMs=1500" \
  --data-urlencode "ipInfoProviderName=maxmind"
```

The response is an NDJSON event stream. Multiple sources or targets are comma-separated, for example `targets=1.1.1.1,8.8.8.8`.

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
```

## Renew tokens

Tokens expire 30 days after each setup run. To renew both without changing an existing `JWT_SECRET`:

```bash
./setup.sh
docker compose up -d --no-deps --force-recreate agent
```

The agent must be recreated to read its new token. Use the new `API_JWT_TOKEN` for subsequent host curl requests. Because JWT validation is stateless, old unexpired tokens are not revoked merely by issuing replacements.

## Security boundaries

- Hub API access requires a valid token (`--allow-anonymous=false`). The API is published only on host loopback in this profile.
- The agent has `NET_RAW` and no target CIDR/domain restrictions. It can probe addresses reachable from its container, including private or link-local destinations. Keep the API private and add deliberate `--respond-range` / `--domain-respond-range` rules before reusing this configuration in a less trusted environment.
- Agent IPInfo providers are local MaxMind only. External IPRegistry, IP2Location, IPInfo Lite, and DN42 endpoints are explicitly empty, preventing accidental API-token forwarding to those default services.
- `API_JWT_TOKEN` is not injected into any container. `AGENT_JWT_TOKEN` is injected only into the agent. `JWT_SECRET` is injected only into the hub.
- `pull_policy: never` applies to the locally built CloudPing application image. It does **not** make builds offline: the root Dockerfile still needs its Node/Golang/Debian base images, npm modules, Go modules, and Debian packages. Those base/build dependencies may be downloaded from their upstream registries.
