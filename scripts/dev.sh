#!/usr/bin/env bash
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"

source "$root_dir/scripts/load-env.sh"
load_env_defaults "$root_dir/.env"

bash scripts/prepare-local-infrastructure.sh

# Logs can hold one-time codes, so keep them private to this user.
umask 077
tmp_dir="$(mktemp -d "${TMPDIR:-/tmp}/kredit-dev.XXXXXX")"
printf 'API and worker logs: %s\n' "$tmp_dir"
pids=()
cleanup() {
  trap - EXIT INT TERM
  # Started directly rather than through "go run", so these are the processes
  # themselves and not a parent that leaves them running.
  for pid in ${pids[@]+"${pids[@]}"}; do kill "$pid" 2>/dev/null || true; done
  wait ${pids[@]+"${pids[@]}"} 2>/dev/null || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

go build -o "$tmp_dir/" ./cmd/api ./cmd/worker
"$tmp_dir/api" >"$tmp_dir/api.log" 2>&1 &
pids+=("$!")
"$tmp_dir/worker" >"$tmp_dir/worker.log" 2>&1 &
pids+=("$!")
# Bind the dev server to loopback unless explicitly exposed; the Vite proxy
# reaches the API on this machine either way.
pnpm --dir web dev --host "${DEV_WEB_HOST:-127.0.0.1}"
