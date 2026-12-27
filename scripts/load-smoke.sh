#!/usr/bin/env bash
set -euo pipefail

: "${BASE_URL:=http://localhost:8080}"
case "$BASE_URL" in
  http://localhost*|http://127.0.0.1*|http://\[::1\]*) ;;
  *)
    if [ "${ALLOW_REMOTE_LOAD:-0}" != "1" ]; then
      printf '%s\n' "Refusing to run load smoke against non-local target ($BASE_URL). Set ALLOW_REMOTE_LOAD=1 to override." >&2
      exit 2
    fi
    ;;
esac
if ! command -v k6 >/dev/null 2>&1; then printf '%s\n' 'k6 is not installed; load smoke skipped.' >&2; exit 2; fi
k6 run --env BASE_URL="$BASE_URL" tests/load/smoke.js
