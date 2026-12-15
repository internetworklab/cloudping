#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

./e2e/start-mongodb.sh
./e2e/start-turn.sh

if [[ -z "${TURN_EXTERNAL_IP:-}" ]] && command -v ipconfig >/dev/null 2>&1; then
  TURN_EXTERNAL_IP=$(ipconfig getifaddr en0 || true)
fi
export TURN_EXTERNAL_IP=${TURN_EXTERNAL_IP:-127.0.0.1}
export CLOUDPING_TEST_MONGODB_URI="${CLOUDPING_TEST_MONGODB_URI:-mongodb://127.0.0.1:${MONGODB_PORT:-27018}/?replicaSet=rs0&directConnection=true}"
export CLOUDPING_TEST_TURN_URL="${CLOUDPING_TEST_TURN_URL:-turn:${TURN_EXTERNAL_IP}:${TURN_PORT:-3478}?transport=udp}"
# Disposable credentials for the local coturn container only.
export CLOUDPING_TEST_TURN_USERNAME="${CLOUDPING_TEST_TURN_USERNAME:-cloudping-e2e}"
export CLOUDPING_TEST_TURN_CREDENTIAL="${CLOUDPING_TEST_TURN_CREDENTIAL:-cloudping-e2e-password}"

go test -count=1 ./pkg/backhaul ./pkg/agent ./pkg/task ./pkg/taskapi ./pkg/taskmongo ./pkg/hubconfig ./pkg/hubconfigmongo ./pkg/source ./pkg/taskclient ./pkg/taskmock ./pkg/agentexec ./pkg/cli ./e2e
