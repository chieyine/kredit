#!/usr/bin/env bash
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"

if [[ ! -f .env ]]; then
  install -m 0600 .env.example .env
  printf 'Created .env from .env.example; review development values before use.\n'
fi

source "$root_dir/scripts/load-env.sh"
load_env_defaults "$root_dir/.env"
source "$root_dir/scripts/pg-url.sh"
# Check the target before anything is migrated or seeded, not halfway through.
case "${APP_ENV:-}" in
  development|test) ;;
  *) printf 'Bootstrap requires APP_ENV=development or APP_ENV=test.\n' >&2; exit 1 ;;
esac
pg_require_local "${DATABASE_DIRECT_URL:-${DATABASE_URL:-}}" 'Bootstrap'

printf '%s\n' 'Checking local toolchain...'
bash scripts/check-tools.sh

printf '%s\n' 'Starting local infrastructure...'
bash scripts/prepare-local-infrastructure.sh

printf '%s\n' 'Preparing Go dependencies and schema...'
go mod download
pnpm install --frozen-lockfile
go run ./cmd/migrate
bash scripts/configure-development-database.sh
APP_ENV=development go run ./cmd/seed

printf '%s\n' 'Running available generators...'
bash scripts/generate.sh

printf '%s\n' 'Bootstrap complete.'
