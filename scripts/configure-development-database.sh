#!/usr/bin/env bash
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"
source "$root_dir/scripts/load-env.sh"
source "$root_dir/scripts/pg-url.sh"
load_env_defaults "$root_dir/.env"

case "${APP_ENV:-}" in
  development|test) ;;
  *) printf '%s\n' 'Development login configuration requires APP_ENV=development or APP_ENV=test.' >&2; exit 1 ;;
esac

database_admin_url="${DATABASE_DIRECT_URL:-${DATABASE_URL:-}}"
: "${database_admin_url:?DATABASE_DIRECT_URL or DATABASE_URL is required}"
role_admin_url="${DATABASE_ROLE_ADMIN_URL:-$database_admin_url}"
# .env supplies any URL the caller left out. Without this check, the roles of one
# database could be changed while the caller was working on another.
if [[ "$(pg_target "$role_admin_url")" != "$(pg_target "$database_admin_url")" ]]; then
  printf 'DATABASE_ROLE_ADMIN_URL must name the same server and database as DATABASE_DIRECT_URL or DATABASE_URL.\n' >&2
  exit 1
fi
pg_require_local "$role_admin_url" 'Installing the development passwords'

app_password="${KREDIT_APP_DB_PASSWORD:-kredit-app-development-only}"
worker_password="${KREDIT_WORKER_DB_PASSWORD:-kredit-worker-development-only}"
backup_password="${KREDIT_BACKUP_DB_PASSWORD:-kredit-backup-development-only}"

pg_with_url "$role_admin_url" psql -X -v ON_ERROR_STOP=1 -f infra/postgres/roles.sql
# Send the passwords on standard input, so that they never appear in arguments.
set_password() { printf "\\set %s '%s'\n" "$1" "$(printf '%s' "$2" | sed -e 's/\\/\\\\/g' -e "s/'/''/g")"; }
{
  set_password app_login_password "$app_password"
  set_password worker_login_password "$worker_password"
  set_password backup_login_password "$backup_password"
  printf '\\set demote_owner true\n'
  cat infra/postgres/development-logins.sql
} | pg_with_url "$role_admin_url" psql -X -v ON_ERROR_STOP=1 -f -

printf '%s\n' 'Development database roles configured.'
