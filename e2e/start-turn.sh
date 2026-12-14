#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
COMPOSE=(docker compose -p cloudping-e2e-turn -f "$ROOT/e2e/turn.compose.yaml")

if [[ "${1:-}" == "--stop" ]]; then
  "${COMPOSE[@]}" down
  exit 0
fi

if [[ -z "${TURN_EXTERNAL_IP:-}" ]] && command -v ipconfig >/dev/null 2>&1; then
  TURN_EXTERNAL_IP=$(ipconfig getifaddr en0 || true)
fi
export TURN_EXTERNAL_IP=${TURN_EXTERNAL_IP:-127.0.0.1}

"${COMPOSE[@]}" up -d

for _ in {1..30}; do
  status=$("${COMPOSE[@]}" ps --format json 2>/dev/null || true)
  if [[ "$status" == *'"running"'* ]]; then
    printf 'Local coturn container is running; the Pion E2E verifies relay allocation and traffic.\n'
    printf 'TURN URL: turn:%s:%s?transport=udp\n' "$TURN_EXTERNAL_IP" "${TURN_PORT:-3478}"
    exit 0
  fi
  sleep 1
done

printf 'coturn container did not remain running.\n' >&2
exit 1
