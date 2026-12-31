#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

go test -count=1 ./pkg/backhaul ./pkg/agent ./pkg/task ./pkg/taskapi ./pkg/hubrtc ./pkg/source ./pkg/taskclient ./pkg/taskmock ./pkg/agentexec ./pkg/cli ./e2e
