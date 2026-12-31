#!/usr/bin/env bash
#
# run_integration_demo.sh — self-contained integration test for CloudPing.
#
# Builds the binary (unless SKIP_BUILD=1), starts MongoDB, generates throwaway
# server TLS material, and spins up a hub + one demo agent + one software IPInfo
# provider. Tests use the public persistent /api/v1 API and task CLI. Agent probes travel
# through a WebRTC DataChannel negotiated over outbound QUIC control signaling.
#
# No .env mutation is performed: an ephemeral JWT_SECRET is generated per run,
# and a fresh token is signed via `bin/globalping jwt sign`.
#
# Raw-socket tests (ICMP ping/traceroute) require root privileges on non-Linux
# hosts. The script auto-detects privilege (euid==0 or setuid-root binary); if
# missing, those tests are SKIPPED and the exact sudo command is printed.
#
# Env knobs (all optional):
#   HUB_PUBLIC_PORT=8084   hub public HTTP API
#   HUB_QUIC_PORT=18449    hub JWT-authenticated QUIC listener
#   MONGODB_PORT=27018     loopback MongoDB port used by e2e/start-mongodb.sh
#   NODE_NAME=demo-agent-1
#   SKIP_BUILD=1           reuse existing bin/globalping
#   KEEP_RUNNING=1         don't stop hub/agent/provider on exit
#   DISABLE_V6=1           skip the IPv6 ping test
#   VERBOSE=1              print complete CLI output
#
# NOTE: rebuilding replaces bin/globalping, which drops the setuid-root bit.
# After a rebuild, re-apply: sudo chown root:wheel bin/globalping && sudo chmod u+s bin/globalping
# (or use SKIP_BUILD=1 when the code hasn't changed).
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$PROJECT_ROOT"

BIN="$PROJECT_ROOT/bin/globalping"
HUB_PUBLIC_PORT="${HUB_PUBLIC_PORT:-8084}"
HUB_QUIC_PORT="${HUB_QUIC_PORT:-18449}"
NODE_NAME="${NODE_NAME:-demo-agent-1}"
HUB_URL="http://127.0.0.1:${HUB_PUBLIC_PORT}"
HUB_API="${HUB_URL}/api"

WORKDIR="$(mktemp -d /tmp/cloudping-itest.XXXXXX)"
HUB_LOG="$WORKDIR/hub.log"
AGENT_LOG="$WORKDIR/agent.log"
PROVIDER_LOG="$WORKDIR/ipinfo-provider.log"

N_PASS=0; N_FAIL=0; N_SKIP=0
declare -a FAILED_TESTS=()

c_green=$'\033[32m'; c_red=$'\033[31m'; c_yellow=$'\033[33m'; c_dim=$'\033[2m'; c_reset=$'\033[0m'
log()  { printf '%s[itest]%s %s\n' "$c_dim" "$c_reset" "$*"; }
pass() { N_PASS=$((N_PASS+1)); printf '  %sPASS%s %s\n' "$c_green" "$c_reset" "$1"; }
fail() { N_FAIL=$((N_FAIL+1)); FAILED_TESTS+=("$1"); printf '  %sFAIL%s %s\n' "$c_red" "$c_reset" "$1"; }
skip() { N_SKIP=$((N_SKIP+1)); printf '  %sSKIP%s %s (%s)\n' "$c_yellow" "$c_reset" "$1" "$2"; }

HUB_PID=""; AGENT_PID=""; PROVIDER_PID=""
cleanup() {
  if [ "${KEEP_RUNNING:-0}" = "1" ]; then
    log "KEEP_RUNNING=1, leaving processes up (logs in $WORKDIR)"
    return
  fi
  for pid in "$AGENT_PID" "$PROVIDER_PID" "$HUB_PID"; do
    [ -n "$pid" ] && kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
  log "stopped demo processes; MongoDB remains available for reruns (logs in $WORKDIR)"
}
trap cleanup EXIT

# ---------------------------------------------------------------- preflight
for tool in curl jq openssl docker python3; do
  command -v "$tool" >/dev/null || { echo "missing dependency: $tool" >&2; exit 2; }
done

./buildversion.sh
if [ "${SKIP_BUILD:-0}" != "1" ]; then
  log "building bin/globalping ..."
  go build -o "$BIN" ./cmd/globalping
fi
[ -x "$BIN" ] || { echo "binary not found: $BIN (run without SKIP_BUILD=1)" >&2; exit 2; }

for f in GeoLite2-City.mmdb GeoLite2-ASN.mmdb; do
  [ -f "$f" ] || { echo "missing $f — run scripts/fetch-mmdb-files.sh first" >&2; exit 2; }
done

./e2e/start-mongodb.sh
export CLOUDPING_MONGODB_URI="mongodb://127.0.0.1:${MONGODB_PORT:-27018}/?replicaSet=rs0&directConnection=true"

# Use one throwaway self-signed server certificate. Clients explicitly use
# --insecure for this local-only test; no private CA is created or trusted.
CERT_DIR="$WORKDIR/certs"
mkdir -p "$CERT_DIR"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -keyout "$CERT_DIR/peer-key.pem" \
  -out "$CERT_DIR/peer.pem" \
  -subj "/CN=cloudping-hub.example.com" \
  -addext "subjectAltName=DNS:cloudping-hub.example.com,DNS:localhost,IP:127.0.0.1,IP:0:0:0:0:0:0:0:1" \
  -addext "extendedKeyUsage=serverAuth"
PEER_PEM="$CERT_DIR/peer.pem"; PEER_KEY_PEM="$CERT_DIR/peer-key.pem"

# raw-socket privilege detection (needed for ICMP ping/traceroute on macOS)
RAW_OK=0
if [ "$(id -u)" = "0" ]; then
  RAW_OK=1
elif [ -n "$(find "$BIN" -user root -perm -4000 2>/dev/null)" ]; then
  RAW_OK=1
fi

# ephemeral JWT secret + fresh token; exported env beats .env (godotenv won't override)
export JWT_SECRET="$(openssl rand -hex 32)"
TOKEN="$("$BIN" jwt sign 2>/dev/null)"
[ -n "$TOKEN" ] || { echo "failed to sign JWT token" >&2; exit 2; }
export JWT_TOKEN="$TOKEN"
AUTH="Authorization: bearer $TOKEN"

# Do not kill unrelated hub/agent processes. Select unused ports with the env
# knobs above when another development instance is running.

# ------------------------------------------------------------------- launch
log "starting hub (public :${HUB_PUBLIC_PORT}, quic :${HUB_QUIC_PORT}) ..."
nohup "$BIN" hub \
  --server-cert="$PEER_PEM" \
  --server-cert-key="$PEER_KEY_PEM" \
  --public-http-listen-address=":${HUB_PUBLIC_PORT}" \
  --jwt-quic-listen-address=":${HUB_QUIC_PORT}" \
  --min-pkt-interval=30ms \
  --max-pkt-timeout=3000ms \
  --jwt-auth-secret-from-env=JWT_SECRET \
  --maxmind-city-mmdb=GeoLite2-City.mmdb \
  --maxmind-asn-mmdb=GeoLite2-ASN.mmdb \
  > "$HUB_LOG" 2>&1 &
HUB_PID=$!

for i in $(seq 1 30); do
  curl -sf -o /dev/null -H "$AUTH" "$HUB_API/version" && break
  sleep 0.5
  [ "$i" = "30" ] && { echo "hub failed to start; log:" >&2; tail -20 "$HUB_LOG" >&2; exit 2; }
done

log "starting software IPInfo provider ..."
nohup "$BIN" ipinfo register \
  --quic-server-address="127.0.0.1:${HUB_QUIC_PORT}" \
  --server-name=cloudping-hub.example.com \
  --insecure \
  --node-name=ipinfo-itest-1 \
  --provider-name=auto \
  --maxmind-city-mmdb=GeoLite2-City.mmdb \
  --maxmind-asn-mmdb=GeoLite2-ASN.mmdb \
  --ipregistry-api-endpoint= \
  --ip2location-api-endpoint= \
  --ipinfo-lite-api-endpoint= \
  --ipinfo-provider-search-order=maxmind \
  --dn42-ip2location-api-endpoint= \
  > "$PROVIDER_LOG" 2>&1 &
PROVIDER_PID=$!

log "starting agent '$NODE_NAME' ..."
nohup "$BIN" agent \
  --quic-server-address="127.0.0.1:${HUB_QUIC_PORT}" \
  --server-name=cloudping-hub.example.com \
  --insecure \
  --node-name="$NODE_NAME" \
  --exact-location-lat-lon="34.0200392,-118.7413874" \
  --country-code=US --city-name="Los Angeles" --asn=AS12345 --isp="Example LLC" \
  > "$AGENT_LOG" 2>&1 &
AGENT_PID=$!

for i in $(seq 1 40); do
  if curl -sf -H "$AUTH" "$HUB_API/v1/sources" 2>/dev/null | jq -e --arg n "$NODE_NAME" \
      '.items[] | select(.node_name == $n and (.capabilities | index("ping") != null))' >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
  [ "$i" = "40" ] && { echo "agent failed to register; logs:" >&2; tail -20 "$AGENT_LOG" >&2; exit 2; }
done
log "agent registered with hub"
pass "GET /api/v1/sources shows $NODE_NAME with ping capability"

PROVIDER_READY=0
for i in $(seq 1 40); do
  if "$BIN" ipinfo query --hub-url="$HUB_API" --provider=auto 1.1.1.1 > "$WORKDIR/ipinfo-query.ndjson" 2>/dev/null \
      && jq -se 'length == 1 and .[0].err == null and .[0].result != null' "$WORKDIR/ipinfo-query.ndjson" >/dev/null 2>&1; then
    PROVIDER_READY=1
    break
  fi
  sleep 0.5
done
if [ "$PROVIDER_READY" = "1" ]; then
  pass "ipinfo register over QUIC and ipinfo query through hub"
else
  fail "software IPInfo provider failed to register or answer"
  tail -20 "$PROVIDER_LOG" >&2
fi

# ------------------------------------------------------------------ helpers
# run_cli <name> <expected-output> <cli-args...>
run_cli() {
  local name="$1" expected="$2"
  shift 2
  local out="$WORKDIR/$(echo "$name" | tr ' /' '__').txt"
  if CLOUDPING_JWT_TOKEN="$TOKEN" "$BIN" cli --hub-url="$HUB_API" "$@" >"$out" 2>&1 \
      && grep -Fq "$expected" "$out"; then
    pass "$name"
  else
    fail "$name"
    sed 's/^/    /' "$out" | head -20
  fi
  if [ "${VERBOSE:-0}" = "1" ]; then cat "$out"; fi
}

# -------------------------------------------------------------------- tests
log "running current API tests against $HUB_API ..."

if curl -sf -H "$AUTH" "$HUB_API/version" | jq -e '.HEAD | length > 0' >/dev/null; then
  pass "GET /api/version"
else
  fail "GET /api/version"
fi

legacy_removed=1
for path in ping conns v1/sources mcp; do
  status="$(curl -sS -o /dev/null -w '%{http_code}' -H "$AUTH" "$HUB_URL/$path")"
  if [ "$status" != "404" ]; then
    legacy_removed=0
  fi
done
if [ "$legacy_removed" = "1" ]; then
  pass "legacy and bare API paths are absent"
else
  fail "legacy or bare API paths still have registered routes"
fi

if [ "$RAW_OK" = "1" ]; then
  run_cli "icmp-ping-127.0.0.1" "3 packets transmitted, 3 received" \
    ping --source="$NODE_NAME" --transport=ndjson -c 3 --interval=100ms --timeout=1500ms 127.0.0.1
  run_cli "traceroute-127.0.0.1" "traceroute to 127.0.0.1" \
    traceroute --source="$NODE_NAME" --transport=ndjson -c 1 --max-hops=3 --interval=100ms --timeout=1500ms 127.0.0.1

  if [ "${DISABLE_V6:-0}" != "1" ]; then
    out="$WORKDIR/icmp6.txt"
    if ! python3 -c 'import socket; s = socket.socket(socket.AF_INET6); s.bind(("::1", 0)); s.close()' >/dev/null 2>&1; then
      skip "icmp6-ping-::1" "host has no IPv6 loopback"
    else
      run_cli "icmp6-ping-::1" "2 packets transmitted, 2 received" \
        ping --source="$NODE_NAME" --transport=ndjson -c 2 -6 --interval=100ms --timeout=1500ms ::1
    fi
  fi
else
  for t in "icmp-ping" "traceroute" "icmp6-ping"; do
    skip "$t" "needs root raw sockets"
  done
  echo
  echo "  To enable raw-socket tests, either re-run as root or make the binary setuid-root once:"
  echo "    sudo chown root:wheel $BIN && sudo chmod u+s $BIN"
  echo
fi

# ------------------------------------------------------------------ summary
echo
log "done: ${c_green}${N_PASS} passed${c_reset}, ${c_red}${N_FAIL} failed${c_reset}, ${c_yellow}${N_SKIP} skipped${c_reset}"
if [ "$N_FAIL" -gt 0 ]; then
  printf '  failed tests: %s\n' "${FAILED_TESTS[*]}"
  echo "  hub log:    $HUB_LOG"
  echo "  agent log:  $AGENT_LOG"
  echo "  ipinfo log: $PROVIDER_LOG"
  exit 1
fi
