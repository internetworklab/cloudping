# CloudPing profile-1: public Web + hub + agent

This profile starts six containers:

- `mongodb`: required single-node replica set for persistent Tasks, with no host port;
- `hub`: private hub API on container port `8082`, plus JWT-over-QUIC agent/provider registration on `18448/udp`;
- `agent`: one raw-socket-capable probe with no IPInfo credentials or MMDB dependency;
- `ipinfo`: one independently scalable software provider using local MaxMind MMDB files;
- `gateway`: `globalping web` on **`8092`**, serving the frontend embedded in the locally built root image and handling GitHub OAuth plus the visitor fallback login;
- `edge`: a locally built `cloudping-web`/`prod-caddy` Caddy reverse proxy.

Only Caddy is published to the host: `80/tcp`, `443/tcp`, and `443/udp` for HTTP/3. Hub, gateway, and MongoDB ports stay inside the Compose network. MongoDB, Caddy `/data`, and Caddy `/config` use named volumes. The Hub waits for the health check to initialize MongoDB `rs0` before starting.

## Prerequisites and public inputs

- Docker with the Compose plugin, OpenSSL, `curl`, and `jq`.
- A public DNS name whose A/AAAA records point to this host.
- Public reachability through the firewall/NAT on ports 80 and 443. Caddy needs these to issue and serve public TLS certificates; 443/udp enables HTTP/3 but normal HTTPS uses 443/tcp.
- A GitHub OAuth App. Set its homepage to `https://YOUR_DOMAIN/` and its authorization callback URL to exactly:

  ```text
  https://YOUR_DOMAIN/login/as/github/auth
  ```

## 1. Prepare MaxMind MMDB files

Download **GeoLite2 City** and **GeoLite2 ASN** from MaxMind's official GeoLite2 page (account/license terms apply):

<https://dev.maxmind.com/geoip/geolite2-free-geolocation-data/>

Place both files at these exact paths before running setup:

```text
mmdb/GeoLite2-City.mmdb
mmdb/GeoLite2-ASN.mmdb
```

Both databases are required and are mounted read-only into hub (for its explicit proxy) and `ipinfo` (for enrichment), not into the agent.

## 2. Configure the domain, GitHub OAuth, and node metadata

```bash
cp .env.example .env
chmod 600 .env
```

Edit `.env`:

- replace `cloudping.example.com` with the public DNS name only, without scheme or path;
- set `GITHUB_OAUTH_CLIENT_ID` and `GITHUB_OAUTH_APP_SECRET`;
- adjust `NODE_NAME` and advertised location/ASN metadata.

Leave `JWT_SECRET`, `AGENT_JWT_TOKEN`, and `API_JWT_TOKEN` empty for the first run. Setup preserves a nonempty existing JWT secret or generates a random 256-bit hex value. The secret is injected only into hub and gateway, allowing the gateway-issued `jwt` browser cookie to authenticate at the hub. It is never injected into the agent.

The `.env` contains the GitHub client secret and bearer credentials. Do not commit or print it.

## 3. Initialize certificates and locally built images

```bash
./setup.sh
```

Setup creates one self-signed server-only certificate when `certs/peer.pem` and `certs/peer-key.pem` are both absent. SANs are `cloudping-hub.internal`, `hub`, `localhost`, and `127.0.0.1`; EKU is `serverAuth`, not `clientAuth`. No private CA or CA private key is created. A partial certificate set is rejected rather than overwritten.

This certificate secures the hub's **JWT-over-QUIC** listener. It is not mTLS: the agent presents a 30-day JWT and uses the explicit `--insecure` local-test switch, never the hub private key or signing secret. Production deployments use the system CA store instead.

Setup then runs `docker compose build hub` and uses that local image to sign separate 30-day agent and API tokens. Both are written to `.env` with mode `0600` without being printed. Existing `JWT_SECRET` is retained, so renewal does not invalidate browser sessions merely because a new agent token is issued.

## 4. Build and start all services

```bash
docker compose up --build -d
docker compose ps
docker compose logs --tail=100 edge
```

The application images are profile-local tags with `pull_policy: never`:

- `cloudping-profile-1-root:local`, built only by the `hub` service and reused by `agent`, `ipinfo`, and `gateway`;
- `cloudping-profile-1-web:local`, built by `edge` from `../../web` with target `prod-caddy`.

No CloudPing image is pulled from GHCR or another prebuilt application registry.

Both builds explicitly set:

```text
NEXT_PUBLIC_GITHUB_LOGIN_URL=/login/as/github/start
NEXT_PUBLIC_GOOGLE_LOGIN_URL=
NEXT_PUBLIC_ENTRA_LOGIN_URL=
NEXT_PUBLIC_IEDON_LOGIN_URL=
NEXT_PUBLIC_KIOUBIT_LOGIN_URL=
NEXT_PUBLIC_VISITOR_LOGIN_URL=/login/as/visitor
NEXT_PUBLIC_ENABLE_ROUTE_QUERY=false
NEXT_PUBLIC_DEFAULT_RESOLVER=127.0.0.11:53
```

The root and Web Dockerfiles declare these build ARGs directly and share `web/scripts/build-with-login-overrides.sh`. Explicit empty values hide the other third-party OAuth buttons, while the nonempty visitor URL retains the fallback login. If an ARG is not supplied by other build consumers, the original `.env.prod` behavior is preserved.

Gateway runs without `--default-backend`, so it serves its embedded frontend. Caddy routes are:

```text
/api/*  -> strip /api -> hub:8082, flush_interval -1
/*      -> gateway:8092
```

The API route is explicitly unbuffered for current `/v1` NDJSON streams. There is no gateway/Caddy proxy loop. The legacy Web probe adapter is temporarily incompatible until its `/v1` migration; the removed `/ping` and `/conns` endpoints are not available.

## 5. Smoke test

Load generated values into the current shell:

```bash
set -a
. ./.env
set +a
```

The login page should return 200, while an unauthenticated root request should redirect to `/login`:

```bash
curl -sS -o /dev/null -w 'login: %{http_code}\n' \
  "https://${DOMAIN}/login"

curl -sS -o /dev/null -w 'root: %{http_code} %{redirect_url}\n' \
  "https://${DOMAIN}/"
```

Complete either GitHub login or the **Sign in as Visitor** fallback in a browser. Both produce an authenticated session; an unauthenticated root request is still redirected to `/login`. Verify the current Source API independently with the generated host API token:

```bash
curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "https://${DOMAIN}/api/v1/sources" | jq .
```

Wait until the configured node appears in `.items` with `ping` capability, then run a persistent-Task Ping from a short-lived CLI process:

```bash
docker compose exec -T \
  -e CLOUDPING_JWT_TOKEN="${API_JWT_TOKEN}" \
  agent /usr/local/bin/globalping cli --hub-url=http://hub:8082 \
  ping --source="${NODE_NAME}" --transport=ndjson -c 3 \
  --interval=100ms --timeout=1500ms 127.0.0.1
```

Verify local MaxMind City and ASN lookups:

```bash
curl -fsS \
  -H "Authorization: Bearer ${API_JWT_TOKEN}" \
  "https://${DOMAIN}/api/proxy/maxmind?ip=1.1.1.1" | jq .
```

Additional diagnostics:

```bash
docker compose logs --tail=100 hub
docker compose logs --tail=100 agent
docker compose logs --tail=100 ipinfo
docker compose logs --tail=100 gateway
```

## Renew tokens

Each setup run signs tokens valid for 720 hours (30 days):

```bash
./setup.sh
docker compose up -d --no-deps --force-recreate agent ipinfo
```

The agent and provider must be recreated to read their new token. Use the new `API_JWT_TOKEN` for future host requests. Old unexpired JWTs remain valid until expiry because the hub is stateless; renewal is not revocation.

## Public security boundaries

- Hub sets `--allow-anonymous=false --reject-visitor=false`; gateway also accepts visitor subjects. Unauthenticated requests are rejected, while `/login/as/visitor` remains available as a fallback. GitHub is the only third-party OAuth provider offered by the built frontend, and other OAuth credentials are not injected.
- This is **not a GitHub-user allowlist**. Any GitHub account that can complete OAuth may obtain a session unless deployment-level authorization is added elsewhere. Review this before exposing the service to untrusted users.
- Authenticated users can ask the agent to probe arbitrary destinations. The agent has `NET_RAW` and no default CIDR/domain target restrictions, so internal, private, link-local, and cloud-metadata addresses may be reachable. Add deliberate `--respond-range` and `--domain-respond-range` restrictions and appropriate authorization before public use.
- `API_JWT_TOKEN` is for host curl and is not injected into any service. `AGENT_JWT_TOKEN` goes only to agent. GitHub OAuth credentials go only to gateway. Hub and gateway alone share `JWT_SECRET`.
- Agent IPInfo providers are local MaxMind only; all other external IPInfo endpoints are explicitly empty. TUI, Telegram bot, and external Route/MRT services are not part of this profile. The Hub still provides its built-in MCP endpoint through `/api/mcp`, with no standalone MCP service.
- `pull_policy: never` applies only to the local CloudPing application images. Builds still need Node/Golang/Debian/Caddy base images and may download npm modules, Go modules, and Debian packages. The unused `prod-nginx` stage is retained for parity with the source Dockerfile but is not built when targeting `prod-caddy`.
