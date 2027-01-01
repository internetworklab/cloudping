#!/usr/bin/env bash
#
# run_web_integration_test.sh — integration test for Hub-hosted Web and API.
#
# Builds the Next.js static export into the Go binary, starts one real Hub with
# a temporary MongoDB replica set, and verifies embedded static assets, Web/API
# authentication, visitor login, and the public /api route boundary. The Hub is
# the only CloudPing server process: /login is a static page, while login actions
# and every dynamic public API live below /api.
#
# Env knobs (all optional):
#   HUB_PORT=18092                  loopback Hub plain-HTTP port
#   MONGODB_PORT=27018              loopback MongoDB port when Compose starts it
#   CLOUDPING_MONGODB_URI=...       reuse this replica set instead of starting Docker
#   SKIP_BUILD=1                    reuse existing bin/globalping
#   SKIP_WEB_BUILD=1                never run npm; fail if web/out is missing
#   FORCE_WEB_BUILD=1               rebuild web/out even if it exists
#   KEEP_RUNNING=1                  do not stop the Hub on exit
#   VERBOSE=1                       print the Hub log at the end
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$PROJECT_ROOT"

BIN="$PROJECT_ROOT/bin/globalping"
HUB_PORT="${HUB_PORT:-18092}"
HUB_URL="http://127.0.0.1:${HUB_PORT}"
API_URL="${HUB_URL}/api"

WORKDIR="$(mktemp -d /tmp/cloudping-hub-web-itest.XXXXXX)"
HUB_LOG="$WORKDIR/hub.log"

N_PASS=0; N_FAIL=0; N_SKIP=0
declare -a FAILED_TESTS=()

c_green=$'\033[32m'; c_red=$'\033[31m'; c_yellow=$'\033[33m'; c_dim=$'\033[2m'; c_reset=$'\033[0m'
log()  { printf '%s[itest]%s %s\n' "$c_dim" "$c_reset" "$*"; }
pass() { N_PASS=$((N_PASS+1)); printf '  %sPASS%s %s\n' "$c_green" "$c_reset" "$1"; }
fail() { N_FAIL=$((N_FAIL+1)); FAILED_TESTS+=("$1"); printf '  %sFAIL%s %s\n' "$c_red" "$c_reset" "$1"; }
skip() { N_SKIP=$((N_SKIP+1)); printf '  %sSKIP%s %s (%s)\n' "$c_yellow" "$c_reset" "$1" "$2"; }

HUB_PID=""
cleanup() {
  local exit_status=$?
  if [ "${KEEP_RUNNING:-0}" = "1" ]; then
    log "KEEP_RUNNING=1, leaving the Hub running (logs in $WORKDIR)"
    return "$exit_status"
  fi
  if [ -n "$HUB_PID" ]; then
    kill "$HUB_PID" 2>/dev/null || true
  fi
  wait 2>/dev/null || true
  log "stopped the Hub; MongoDB remains available for reruns (logs in $WORKDIR)"
  return "$exit_status"
}
trap cleanup EXIT

# ---------------------------------------------------------------- preflight
for tool in curl jq openssl; do
  command -v "$tool" >/dev/null || { echo "missing dependency: $tool" >&2; exit 2; }
done

./buildversion.sh
if [ "${FORCE_WEB_BUILD:-0}" = "1" ] || [ ! -f web/out/index.html ]; then
  if [ "${SKIP_WEB_BUILD:-0}" = "1" ]; then
    echo "web/out/index.html missing and SKIP_WEB_BUILD=1" >&2
    exit 2
  fi
  command -v npm >/dev/null || {
    echo "web/out/index.html missing and npm not installed; build the frontend first (cd web && npm ci && npm run build)" >&2
    exit 2
  }
  log "building frontend assets (npm ci && npm run build) ..."
  ( cd web && npm ci && npm run build )
  touch web/out/.gitkeep
fi
[ -f web/out/index.html ] || { echo "web/out/index.html not found" >&2; exit 2; }

if [ "${SKIP_BUILD:-0}" != "1" ]; then
  log "building bin/globalping (with embedded web assets) ..."
  go build -o "$BIN" ./cmd/globalping
fi
[ -x "$BIN" ] || { echo "binary not found: $BIN (run without SKIP_BUILD=1)" >&2; exit 2; }

if [ -z "${CLOUDPING_MONGODB_URI:-}" ]; then
  command -v docker >/dev/null || { echo "missing dependency: docker (or provide CLOUDPING_MONGODB_URI)" >&2; exit 2; }
  ./e2e/start-mongodb.sh
  export CLOUDPING_MONGODB_URI="mongodb://127.0.0.1:${MONGODB_PORT:-27018}/?replicaSet=rs0&directConnection=true"
else
  log "using the explicitly provided MongoDB replica set"
fi
export JWT_SECRET="$(openssl rand -hex 32)"

NEXT_CHUNK="$(cd web/out && find _next -name '*.js' | head -1 || true)"
FLAG_FILE="$(cd web/out && find flags -name '*.svg' 2>/dev/null | head -1 || true)"
[ -n "$NEXT_CHUNK" ] || { echo "no _next js chunks found in web/out" >&2; exit 2; }

# ------------------------------------------------------------------- launch
log "starting Hub on :${HUB_PORT} (embedded Web + public /api) ..."
nohup "$BIN" hub \
  --public-http-listen-address=":${HUB_PORT}" \
  --jwt-quic-listen-address= \
  --mtls-quic-listen-address= \
  --mtls-websocket-listen-address= \
  --task-executor=none \
  --jwt-auth-secret-from-env=JWT_SECRET \
  --allow-anonymous=false \
  --reject-visitor=false \
  --redirect-if-no-auth=/login \
  --add-white-list-path=/login \
  --add-white-list-path=/login/ \
  --add-white-list-path=/_next/ \
  > "$HUB_LOG" 2>&1 &
HUB_PID=$!

wait_for() { # <url> <want-status>
  local url="$1" want="$2"
  for i in $(seq 1 60); do
    [ "$(curl -s -o /dev/null -w '%{http_code}' "$url" 2>/dev/null || true)" = "$want" ] && return 0
    kill -0 "$HUB_PID" 2>/dev/null || break
    sleep 0.5
  done
  echo "Hub failed to start (waiting for $want at $url); log:" >&2
  tail -20 "$HUB_LOG" >&2
  exit 2
}

wait_for "$HUB_URL/login" 200

# ------------------------------------------------------------------ helpers
check_status() { # <name> <url> <want-status> [curl args...]
  local name="$1" url="$2" want="$3"; shift 3
  local got
  got="$(curl -s -o /dev/null -w '%{http_code}' "$url" "$@")"
  if [ "$got" = "$want" ]; then
    pass "$name ($want)"
  else
    fail "$name — got status $got, want $want"
  fi
}

check_body() { # <name> <url> <needle> [curl args...]
  local name="$1" url="$2" needle="$3"; shift 3
  local body
  body="$(curl -s "$url" "$@")"
  if printf '%s' "$body" | grep -q -- "$needle"; then
    pass "$name"
  else
    fail "$name — body missing: $needle"
    printf '%s\n' "$body" | head -5 | sed 's/^/    /'
  fi
}

check_headers() { # <name> <url> <want-status> <header-needle> [curl args...]
  local name="$1" url="$2" want="$3" needle="$4"; shift 4
  local resp got
  resp="$(curl -s -D - -o /dev/null "$url" "$@")"
  got="$(printf '%s' "$resp" | head -1 | awk '{print $2}')"
  if [ "$got" != "$want" ]; then
    fail "$name — got status $got, want $want"
    return
  fi
  if printf '%s' "$resp" | grep -qi -- "$needle"; then
    pass "$name"
  else
    fail "$name — header missing: $needle"
    printf '%s\n' "$resp" | head -10 | sed 's/^/    /'
  fi
}

# -------------------------------------------------------------------- tests
log "running Hub Web/API tests against $HUB_URL ..."

# Providers are data-driven now. Import the visitor used by this suite and
# wait for the running Hub to publish it through its change-stream watcher.
VISITOR_CONFIG="$WORKDIR/visitor-provider.json"
printf '%s\n' '{"providers":[{"id":"visitor","type":"visitor","display_name":"Visitor","enabled":true,"config":{}}]}' > "$VISITOR_CONFIG"
"$BIN" sso import --file="$VISITOR_CONFIG" --mongodb-database=cloudping
wait_for "$API_URL/login/as/visitor" 307

# Static login assets are public; protected Web still redirects to /login.
check_headers "auth: GET / without creds -> static /login" "$HUB_URL/" 307 '^location: .*/login'
check_status  "static: GET /login is public"             "$HUB_URL/login" 200
check_status  "static: GET /_next chunk is public"       "$HUB_URL/$NEXT_CHUNK" 200
check_status  "api: GET /api/version requires auth"       "$API_URL/version" 401
check_status  "api: GET /api/mcp requires auth"           "$API_URL/mcp" 401

# Dynamic visitor login lives below /api and issues the Hub JWT cookie.
VISIT_RESP="$(curl -s -D - -o /dev/null "$API_URL/login/as/visitor")"
VISIT_STATUS="$(printf '%s' "$VISIT_RESP" | head -1 | awk '{print $2}')"
VISIT_TOKEN="$(printf '%s' "$VISIT_RESP" | grep -i '^set-cookie:' | head -1 \
  | sed -E 's/^[Ss]et-[Cc]ookie:[[:space:]]*jwt=([^;]+).*/\1/' | tr -d '\r')"
if [ "$VISIT_STATUS" = "307" ] && [ -n "$VISIT_TOKEN" ]; then
  pass "auth: GET /api/login/as/visitor issues token (307 + jwt cookie)"
else
  fail "auth: visitor login — status=$VISIT_STATUS, token empty=${VISIT_TOKEN:+no}"
fi

if [ -n "$VISIT_TOKEN" ]; then
  AUTH=("Authorization: Bearer $VISIT_TOKEN")

  # Embedded static semantics remain available from the Hub catch-all.
  check_status  "static: GET / with bearer token"          "$HUB_URL/" 200 -H "${AUTH[0]}"
  check_headers "static: / is text/html"                   "$HUB_URL/" 200 '^content-type: text/html' -H "${AUTH[0]}"
  check_status  "static: GET / with jwt cookie"            "$HUB_URL/" 200 -H "Cookie: jwt=$VISIT_TOKEN"
  check_status  "static: GET /login.txt (RSC payload)"     "$HUB_URL/login.txt" 200 -H "${AUTH[0]}"
  check_headers "static: _next assets are immutable"       "$HUB_URL/$NEXT_CHUNK" 200 '^cache-control: .*immutable'
  check_status  "static: GET /favicon.ico"                 "$HUB_URL/favicon.ico" 200 -H "${AUTH[0]}"
  if [ -n "$FLAG_FILE" ]; then
    check_status "static: GET /$FLAG_FILE"                 "$HUB_URL/$FLAG_FILE" 200 -H "${AUTH[0]}"
  else
    skip "static: flags svg" "no flags/*.svg in web/out"
  fi
  check_status  "static: GET /version.txt"                 "$HUB_URL/version.txt" 200 -H "${AUTH[0]}"
  check_body    "static: /version.txt has HEAD"            "$HUB_URL/version.txt" 'HEAD:' -H "${AUTH[0]}"
  check_headers "static: GET /missing -> 404 page"         "$HUB_URL/no/such/page" 404 '^content-type: text/html' -H "${AUTH[0]}"
  check_status  "static: POST / -> 405"                    "$HUB_URL/" 405 -X POST -H "${AUTH[0]}"
  check_status  "static: GET /.gitkeep -> 404"             "$HUB_URL/.gitkeep" 404 -H "${AUTH[0]}"
  check_status  "static: GET /.version.txt -> 404"         "$HUB_URL/.version.txt" 404 -H "${AUTH[0]}"
  check_status  "static: range request -> 206"             "$HUB_URL/login" 206 -H 'Range: bytes=0-10' -H "${AUTH[0]}"

  # Dynamic routes are public only below /api; no old bare API aliases remain.
  check_body    "auth: GET /api/login/profile"              "$API_URL/login/profile" 'visitor-' -H "${AUTH[0]}"
  check_body    "api: GET /api/version"                     "$API_URL/version" 'HEAD' -H "${AUTH[0]}"
  check_status  "api: GET /api/v1/sources"                 "$API_URL/v1/sources" 200 -H "${AUTH[0]}"
  for path in version v1/sources mcp ip-query/providers; do
    check_status "route: bare /$path is not an API alias"   "$HUB_URL/$path" 404 -H "${AUTH[0]}"
  done
fi
check_status "auth: GET / with garbage token -> redirect" "$HUB_URL/" 307 -H "Authorization: Bearer not-a-token"

# ------------------------------------------------------------------ summary
echo
log "done: ${c_green}${N_PASS} passed${c_reset}, ${c_red}${N_FAIL} failed${c_reset}, ${c_yellow}${N_SKIP} skipped${c_reset}"
if [ "${VERBOSE:-0}" = "1" ]; then
  echo "--- $HUB_LOG ---"; sed 's/^/  /' "$HUB_LOG" | tail -30
fi
if [ "$N_FAIL" -gt 0 ]; then
  printf '  failed tests: %s\n' "${FAILED_TESTS[*]}"
  echo "  hub log: $HUB_LOG"
  exit 1
fi
