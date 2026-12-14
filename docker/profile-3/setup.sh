#!/usr/bin/env bash
set -euo pipefail
umask 077

printf '%s\n' \
  'profile-3 is UNAVAILABLE and is only an extension configuration draft.' \
  'No MRT/PostgreSQL/ingest deployment or external Cloudflare account setup is provided.' \
  'Use profile-2 for the runnable local profile; profile-3 setup intentionally does nothing.' >&2
exit 1
