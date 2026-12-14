#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
COMPOSE=(docker compose -p cloudping-e2e-mongodb -f "$ROOT/e2e/mongodb.compose.yaml")

if [[ "${1:-}" == "--stop" ]]; then
  "${COMPOSE[@]}" down
  exit 0
fi

"${COMPOSE[@]}" up -d

for _ in {1..60}; do
  if "${COMPOSE[@]}" exec -T mongodb mongosh --quiet --eval 'db.adminCommand({ping: 1}).ok' 2>/dev/null | grep -q 1; then
    break
  fi
  sleep 1
done

status=$("${COMPOSE[@]}" exec -T mongodb mongosh --quiet --eval 'try { rs.status().ok } catch (_) { 0 }' | tail -n 1)
if [[ "$status" != "1" ]]; then
  "${COMPOSE[@]}" exec -T mongodb mongosh --quiet --eval 'rs.initiate({_id: "rs0", members: [{_id: 0, host: "127.0.0.1:27017"}]})'
fi

for _ in {1..60}; do
  primary=$("${COMPOSE[@]}" exec -T mongodb mongosh --quiet --eval 'try { db.hello().isWritablePrimary ? 1 : 0 } catch (_) { 0 }' | tail -n 1)
  if [[ "$primary" == "1" ]]; then
    printf 'MongoDB replica set primary is ready.\n'
    printf 'export CLOUDPING_TEST_MONGODB_URI=mongodb://127.0.0.1:%s/?replicaSet=rs0\&directConnection=true\n' "${MONGODB_PORT:-27018}"
    exit 0
  fi
  sleep 1
done

printf 'MongoDB did not become a writable primary.\n' >&2
exit 1
