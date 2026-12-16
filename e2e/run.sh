#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

./e2e/start-mongodb.sh

export CLOUDPING_TEST_MONGODB_URI="${CLOUDPING_TEST_MONGODB_URI:-mongodb://127.0.0.1:${MONGODB_PORT:-27018}/?replicaSet=rs0&directConnection=true}"

go test -count=1 ./pkg/backhaul ./pkg/agent ./pkg/task ./pkg/taskapi ./pkg/taskmongo ./pkg/hubrtc ./pkg/source ./pkg/taskclient ./pkg/taskmock ./pkg/agentexec ./pkg/cli ./e2e
