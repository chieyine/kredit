#!/usr/bin/env bash
# Regenerates docs/compliance/runtime-grant-inventory.txt from a migrated
# database that has had infra/postgres/roles.sql applied.
set -euo pipefail
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"; cd "$root_dir"
source "$root_dir/scripts/pg-url.sh"
: "${DATABASE_URL:?DATABASE_URL is required}"
out="docs/compliance/runtime-grant-inventory.txt"
# The header is kept by copying down to this line. Without it the whole old
# file would be copied in front of the new one.
grep -q '^# Regenerate' "$out" || { printf '%s has no "# Regenerate" line; restore its header first.\n' "$out" >&2; exit 1; }
[[ "$(pg_with_url "$DATABASE_URL" psql -X -v ON_ERROR_STOP=1 -A -t -c "SELECT count(*) FROM pg_roles WHERE rolname IN ('kredit_app_login','kredit_worker_login','kredit_backup_login')")" == 3 ]] ||
  { printf 'Install the sign-in roles first (infra/postgres/development-logins.sql), so they are recorded too.\n' >&2; exit 1; }
temporary="$(mktemp "${out}.XXXXXX")"
trap 'rm -f "$temporary"' EXIT
{ sed -n '1,/^# Regenerate/p' "$out"
  pg_with_url "$DATABASE_URL" psql -X -v ON_ERROR_STOP=1 -v include_logins=true -A -t -F' ' -f scripts/db-grant-snapshot.sql | LC_ALL=C sort
} > "$temporary"
chmod 644 "$temporary"
mv "$temporary" "$out"
trap - EXIT
printf 'Wrote %s (%s lines).\n' "$out" "$(grep -cvE '^\s*(#|$)' "$out")"
