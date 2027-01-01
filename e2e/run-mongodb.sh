#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

MONGODB_VERSION="8.0.4"
case "$(uname -s)/$(uname -m)" in
  Darwin/arm64)
    ARCHIVE_ROOT="mongodb-macos-aarch64-${MONGODB_VERSION}"
    ARCHIVE_SHA256="219e3b3d7b31c049ff7bcf7470d38eff704e56df2ac18d4df78425e2985ccf58"
    DOWNLOAD_URL="https://fastdl.mongodb.org/osx/mongodb-macos-arm64-${MONGODB_VERSION}.tgz"
    ;;
  Darwin/x86_64)
    ARCHIVE_ROOT="mongodb-macos-x86_64-${MONGODB_VERSION}"
    ARCHIVE_SHA256="61af8722544f5973e9f5a5f5025460921fe97ca460c61a8d7a9ffabae011982a"
    DOWNLOAD_URL="https://fastdl.mongodb.org/osx/${ARCHIVE_ROOT}.tgz"
    ;;
  Linux/x86_64)
    ARCHIVE_ROOT="mongodb-linux-x86_64-ubuntu2204-${MONGODB_VERSION}"
    ARCHIVE_SHA256="379af0b4faeb8d5263ed4024ff0781021578fbbc0744b368c245fa8045824155"
    DOWNLOAD_URL="https://fastdl.mongodb.org/linux/${ARCHIVE_ROOT}.tgz"
    ;;
  Linux/aarch64|Linux/arm64)
    ARCHIVE_ROOT="mongodb-linux-aarch64-ubuntu2204-${MONGODB_VERSION}"
    ARCHIVE_SHA256="b816bbfe3c5f6413660749768eca495b6410f156341ad5b173fb4f96457a5019"
    DOWNLOAD_URL="https://fastdl.mongodb.org/linux/${ARCHIVE_ROOT}.tgz"
    ;;
  *)
    printf 'Unsupported MongoDB E2E platform: %s/%s\n' "$(uname -s)" "$(uname -m)" >&2
    exit 1
    ;;
esac

TEMP_ROOT="${TMPDIR:-/tmp}"
WORK_DIR=$(mktemp -d "${TEMP_ROOT%/}/cloudping-mongodb-e2e.XXXXXX")
MONGOD_PID=""
cleanup() {
  status=$?
  if [[ -n "$MONGOD_PID" ]] && kill -0 "$MONGOD_PID" 2>/dev/null; then
    kill -TERM "$MONGOD_PID" 2>/dev/null || true
    for _ in {1..50}; do
      if ! kill -0 "$MONGOD_PID" 2>/dev/null; then
        break
      fi
      sleep 0.1
    done
    if kill -0 "$MONGOD_PID" 2>/dev/null; then
      kill -KILL "$MONGOD_PID" 2>/dev/null || true
    fi
  fi
  if [[ -n "$MONGOD_PID" ]]; then
    wait "$MONGOD_PID" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 && -f "$WORK_DIR/mongod.log" ]]; then
    printf '%s\n' '--- isolated mongod log (last 80 lines) ---' >&2
    tail -n 80 "$WORK_DIR/mongod.log" >&2
    printf '%s\n' '--- end isolated mongod log ---' >&2
  fi
  case "$WORK_DIR" in
    "${TEMP_ROOT%/}"/cloudping-mongodb-e2e.*)
      rm -rf -- "$WORK_DIR"
      ;;
    *)
      printf 'Refusing to remove unexpected MongoDB E2E path: %s\n' "$WORK_DIR" >&2
      ;;
  esac
  return "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

ARCHIVE="$WORK_DIR/mongodb.tgz"
printf 'Downloading MongoDB %s for isolated E2E...\n' "$MONGODB_VERSION"
curl --silent --show-error --fail --location --retry 3 --output "$ARCHIVE" "$DOWNLOAD_URL"
if command -v shasum >/dev/null 2>&1; then
  ACTUAL_SHA256=$(shasum -a 256 "$ARCHIVE" | awk '{print $1}')
else
  ACTUAL_SHA256=$(sha256sum "$ARCHIVE" | awk '{print $1}')
fi
if [[ "$ACTUAL_SHA256" != "$ARCHIVE_SHA256" ]]; then
  printf 'MongoDB archive checksum mismatch: got %s, want %s\n' "$ACTUAL_SHA256" "$ARCHIVE_SHA256" >&2
  exit 1
fi
tar -xzf "$ARCHIVE" -C "$WORK_DIR" --strip-components=2 "$ARCHIVE_ROOT/bin/mongod"
chmod +x "$WORK_DIR/mongod"

PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
mkdir -p "$WORK_DIR/db"
URI="mongodb://127.0.0.1:${PORT}/?replicaSet=rs0&directConnection=true"
printf 'Starting isolated mongod on 127.0.0.1:%s...\n' "$PORT"
"$WORK_DIR/mongod" \
  --dbpath "$WORK_DIR/db" \
  --logpath "$WORK_DIR/mongod.log" \
  --bind_ip 127.0.0.1 \
  --port "$PORT" \
  --replSet rs0 \
  --oplogSize 64 \
  --wiredTigerCacheSizeGB 0.25 &
MONGOD_PID=$!

BOOTSTRAP_URI="mongodb://127.0.0.1:${PORT}/?directConnection=true"
go run ./e2e/internal/mongobootstrap -uri "$BOOTSTRAP_URI" -timeout "${MONGODB_BOOTSTRAP_TIMEOUT:-60s}"
export CLOUDPING_TEST_MONGODB_URI="$URI"
printf 'Running real MongoDB E2E with an isolated temporary replica set...\n'
go test -count=1 ./pkg/taskmongo ./pkg/sso ./e2e
