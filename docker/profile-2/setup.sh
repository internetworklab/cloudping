#!/usr/bin/env bash
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

if [[ ! -f .env ]]; then
  printf 'Missing .env. Run: cp .env.example .env\n' >&2
  exit 1
fi

for tool in openssl docker; do
  command -v "$tool" >/dev/null 2>&1 || {
    printf 'Required tool not found: %s\n' "$tool" >&2
    exit 1
  }
done
docker compose version >/dev/null 2>&1 || {
  printf 'Docker Compose is not available.\n' >&2
  exit 1
}

for db in GeoLite2-City.mmdb GeoLite2-ASN.mmdb; do
  if [[ ! -s "mmdb/$db" ]]; then
    printf 'Missing MMDB file: mmdb/%s. See README.md before running setup.\n' "$db" >&2
    exit 1
  fi
done

# .env is a trusted, local operator-owned file. Sourcing it handles quoted
# metadata values in the same way for setup and Compose.
set -a
# shellcheck disable=SC1091
. ./.env
set +a

: "${NODE_NAME:?NODE_NAME must not be empty in .env}"
: "${GITHUB_OAUTH_CLIENT_ID:?GITHUB_OAUTH_CLIENT_ID must not be empty in .env}"
: "${GITHUB_OAUTH_APP_SECRET:?GITHUB_OAUTH_APP_SECRET must not be empty in .env}"
: "${TG_BOT_TOKEN:?TG_BOT_TOKEN must not be empty in .env}"
for domain_var in DOMAIN BOT_DOMAIN MCP_DOMAIN; do
  domain_value="${!domain_var:-}"
  if [[ -z "$domain_value" || "$domain_value" == *"example.com" || "$domain_value" == *"://"* || "$domain_value" == *"/"* ]]; then
    printf 'Set %s to a real public DNS name only, without scheme or path.\n' "$domain_var" >&2
    exit 1
  fi
done
chmod 600 .env

workdir=""
env_tmp=""
cleanup() {
  if [[ -n "$env_tmp" ]]; then
    rm -f -- "$env_tmp"
  fi
  if [[ -n "$workdir" ]]; then
    rm -rf -- "$workdir"
  fi
}
trap cleanup EXIT

upsert_env() {
  local key="$1"
  local value="$2"
  local line
  local found=0

  env_tmp="$(mktemp ./.env.tmp.XXXXXX)"
  while IFS= read -r line || [[ -n "$line" ]]; do
    if [[ "$line" == "${key}="* ]]; then
      printf '%s=%s\n' "$key" "$value" >>"$env_tmp"
      found=1
    else
      printf '%s\n' "$line" >>"$env_tmp"
    fi
  done <.env
  if [[ "$found" -eq 0 ]]; then
    printf '%s=%s\n' "$key" "$value" >>"$env_tmp"
  fi
  chmod 600 "$env_tmp"
  mv "$env_tmp" .env
  env_tmp=""
  chmod 600 .env
}

if [[ -z "${JWT_SECRET:-}" ]]; then
  JWT_SECRET="$(openssl rand -hex 32)"
fi
export JWT_SECRET
upsert_env JWT_SECRET "$JWT_SECRET"

if [[ -z "${MCP_JWT_SECRET:-}" ]]; then
  MCP_JWT_SECRET="$(openssl rand -hex 32)"
fi
if [[ -z "${TG_WS_SECRET:-}" ]]; then
  TG_WS_SECRET="$(openssl rand -hex 32)"
fi
upsert_env MCP_JWT_SECRET "$MCP_JWT_SECRET"
upsert_env TG_WS_SECRET "$TG_WS_SECRET"

mkdir -p certs
chmod 700 certs

cert_count=0
for cert in ca.pem peer.pem peer-key.pem; do
  if [[ -e "certs/$cert" ]]; then
    cert_count=$((cert_count + 1))
  fi
done

if [[ "$cert_count" -eq 0 ]]; then
  workdir="$(mktemp -d "${TMPDIR:-/tmp}/cloudping-profile-certs.XXXXXX")"

  openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 \
    -out "$workdir/ca-key.pem"
  openssl req -x509 -new -sha256 -days 3650 \
    -key "$workdir/ca-key.pem" \
    -subj '/CN=cloudping-profile-internal-ca' \
    -addext 'basicConstraints=critical,CA:TRUE' \
    -addext 'keyUsage=critical,keyCertSign,cRLSign' \
    -out "$workdir/ca.pem"

  openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 \
    -out "$workdir/peer-key.pem"
  openssl req -new -sha256 \
    -key "$workdir/peer-key.pem" \
    -subj '/CN=cloudping-hub.internal' \
    -out "$workdir/peer.csr"

  cat >"$workdir/peer-ext.cnf" <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:cloudping-hub.internal,DNS:hub,DNS:localhost,IP:127.0.0.1
EOF

  openssl x509 -req -sha256 -days 3650 \
    -in "$workdir/peer.csr" \
    -CA "$workdir/ca.pem" \
    -CAkey "$workdir/ca-key.pem" \
    -CAserial "$workdir/ca.srl" \
    -CAcreateserial \
    -extfile "$workdir/peer-ext.cnf" \
    -out "$workdir/peer.pem"

  install -m 600 "$workdir/ca.pem" certs/ca.pem
  install -m 600 "$workdir/peer.pem" certs/peer.pem
  install -m 600 "$workdir/peer-key.pem" certs/peer-key.pem
elif [[ "$cert_count" -ne 3 ]]; then
  printf 'Incomplete certificate set in certs/. Expected ca.pem, peer.pem and peer-key.pem; refusing to overwrite a partial set.\n' >&2
  exit 1
fi

openssl verify -CAfile certs/ca.pem certs/peer.pem >/dev/null
openssl x509 -checkend 0 -noout -in certs/peer.pem >/dev/null || {
  printf 'certs/peer.pem is expired. Replace the certificate set before continuing.\n' >&2
  exit 1
}
chmod 600 certs/ca.pem certs/peer.pem certs/peer-key.pem

# Build once into the profile-local root tag. All other Go services reuse it;
# agent and bot never receive JWT_SECRET or the hub private key.
docker compose build hub

sign_token() {
  local subject="$1"
  local signing_secret="${2:-$JWT_SECRET}"
  local token

  if ! token="$(docker compose run --rm --no-deps -T \
    --entrypoint /usr/local/bin/globalping \
    -e "JWT_SECRET=${signing_secret}" \
    hub jwt sign \
    --issuer=cloudping-hub \
    --subject="$subject" \
    --jwt-valid-ttl=720h \
    --jwt-auth-secret-from-env=JWT_SECRET)"; then
    printf 'Failed to sign token for subject %s.\n' "$subject" >&2
    return 1
  fi

  if [[ ! "$token" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]]; then
    printf 'Token signing returned an unexpected value for subject %s.\n' "$subject" >&2
    return 1
  fi
  printf '%s' "$token"
}

agent_token="$(sign_token "agent:${NODE_NAME}")"
upsert_env AGENT_JWT_TOKEN "$agent_token"
api_token="$(sign_token 'api:local-curl')"
upsert_env API_JWT_TOKEN "$api_token"
tui_token="$(sign_token 'tui:upstream')"
upsert_env TUI_UPSTREAM_JWT_TOKEN "$tui_token"
mcp_upstream_token="$(sign_token 'mcp:upstream')"
upsert_env MCP_UPSTREAM_JWT_TOKEN "$mcp_upstream_token"
bot_upstream_token="$(sign_token 'bot:upstream')"
upsert_env BOT_UPSTREAM_JWT_TOKEN "$bot_upstream_token"
mcp_client_token="$(sign_token 'mcp:client' "$MCP_JWT_SECRET")"
upsert_env MCP_CLIENT_JWT_TOKEN "$mcp_client_token"
chmod 600 .env

printf 'Setup complete. Six 30-day tokens were written to .env without printing them.\n'
printf 'Next: docker compose up --build -d\n'
