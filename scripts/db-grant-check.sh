#!/usr/bin/env bash
set -euo pipefail

# infra/postgres/roles.sql says:
#
#   "New tables are deliberately NOT auto-granted to either runtime role: a
#    migration must make an explicit privilege decision before new data
#    becomes reachable."
#
# ALTER DEFAULT PRIVILEGES does deliver that - but only until roles.sql runs
# again, and every deploy path runs it *after* migrations (ci.yml,
# scripts/db-reset.sh, scripts/configure-development-database.sh). Its
# `GRANT SELECT, INSERT, UPDATE ON ALL TABLES` then sweeps up every table the
# migrations just created. Demonstrated on a live database: a table created
# after roles.sql has no grants, and has INSERT,SELECT,UPDATE the moment
# roles.sql is re-run.
#
# Rather than drop the blanket grant - which would need all 203 existing
# migrations to name their own grants - this gate makes the reach of the
# runtime roles a reviewed fact. A table becoming readable or writable by
# kredit_app or kredit_worker must appear in the inventory, which is a diff a
# human approves. That is the property the comment was claiming.
#
# The snapshot also covers single-column grants, functions (marking those that
# run with their owner's rights), sequences, schemas, default privileges, the
# backup role, the sign-in wrappers and PUBLIC.

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"
source "$root_dir/scripts/pg-url.sh"
: "${DATABASE_URL:?DATABASE_URL is required}"

inventory="docs/compliance/runtime-grant-inventory.txt"
[[ -s "$inventory" ]] || { printf 'Inventory is missing: %s\n' "$inventory" >&2; exit 1; }

actual="$(mktemp)"; expected="$(mktemp)"
trap 'rm -f "$actual" "$expected"' EXIT

# Sign-in wrappers are recorded, but a database that never had passwords
# installed does not have them. Compare them only where they exist.
logins="$(pg_with_url "$DATABASE_URL" psql -X -v ON_ERROR_STOP=1 -A -t -c "SELECT CASE WHEN count(*)=3 THEN 'true' WHEN count(*)=0 THEN 'false' ELSE 'partial' END FROM pg_roles WHERE rolname IN ('kredit_app_login','kredit_worker_login','kredit_backup_login')")"
[[ "$logins" != partial ]] || { printf 'Only some of the three sign-in roles exist; finish or remove them.\n' >&2; exit 1; }

pg_with_url "$DATABASE_URL" psql -X -v ON_ERROR_STOP=1 -v include_logins="$logins" -A -t -F' ' -f scripts/db-grant-snapshot.sql > "$actual"
[[ -s "$actual" ]] || { printf 'No grants were read; refusing to treat that as a match.\n' >&2; exit 1; }

{ grep -vE '^\s*(#|$)' "$inventory" || true; } > "$expected"
if [[ "$logins" == false ]]; then
  { grep -vE '^kredit_(app|worker|backup)_login ' "$expected" || true; } > "$expected.trimmed"
  mv "$expected.trimmed" "$expected"
fi
LC_ALL=C sort -o "$expected" "$expected"
LC_ALL=C sort -o "$actual" "$actual"

if ! diff -u "$expected" "$actual" > /dev/null; then
  printf 'Role reach changed.\n\n' >&2
  printf '+ lines are things a role, or PUBLIC, can now touch, or widened privileges.\n' >&2
  printf '  "definer-function" runs with its owner'"'"'s rights: read it before approving.\n' >&2
  printf '  Confirm the migration intended it, then record it in %s.\n' "$inventory" >&2
  printf -- '- lines are grants that disappeared; confirm that was intended.\n\n' >&2
  diff -u "$expected" "$actual" >&2 || true
  exit 1
fi
printf 'Role grants match the reviewed inventory (%s line(s)).\n' "$(grep -c . "$actual" || true)"
