#!/usr/bin/env bash
set -euo pipefail
umask 077
drill_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
source "$drill_root/scripts/pg-url.sh"

: "${RESTORE_DATABASE_URL:?RESTORE_DATABASE_URL is required and must target an isolated restore database}"
backup_file="${1:?usage: scripts/restore-drill.sh /absolute/path/to/backup.dump}"
if [[ "$backup_file" != /* ]]; then printf 'backup path must be absolute\n' >&2; exit 1; fi
if [[ ! -f "$backup_file" ]]; then printf 'backup file not found\n' >&2; exit 1; fi
# Compare the servers and database names, not the text of the two URLs.
if [[ -n "${DATABASE_URL:-}" && "$(pg_target "$RESTORE_DATABASE_URL")" == "$(pg_target "$DATABASE_URL")" ]]; then printf 'restore target must differ from DATABASE_URL\n' >&2; exit 1; fi
if [[ ! -f "$backup_file.sha256" ]]; then printf 'backup checksum file is required\n' >&2; exit 1; fi
python3 "$drill_root/scripts/verify_backup.py" "$backup_file"
: "${RESTORE_EXPECTED_FINGERPRINT:?source fingerprint from a quiesced database is required}"
[[ -f "$RESTORE_EXPECTED_FINGERPRINT" ]] || { printf 'source fingerprint not found\n' >&2; exit 1; }
# Refuse populated targets, including aliases of the source. No --clean, DROP,
# trigger disabling or RLS disabling on the target is used by this drill.
target_objects="$(pg_with_url "$RESTORE_DATABASE_URL" psql -XAt -v ON_ERROR_STOP=1 -c "
  WITH own AS (SELECT oid FROM pg_catalog.pg_namespace WHERE nspname <> 'information_schema' AND nspname !~ '^pg_')
  SELECT (SELECT count(*) FROM own JOIN pg_catalog.pg_namespace n USING (oid) WHERE n.nspname <> 'public')
       + (SELECT count(*) FROM pg_catalog.pg_class WHERE relnamespace IN (SELECT oid FROM own))
       + (SELECT count(*) FROM pg_catalog.pg_proc WHERE pronamespace IN (SELECT oid FROM own))
       + (SELECT count(*) FROM pg_catalog.pg_type WHERE typnamespace IN (SELECT oid FROM own));")"
if [[ "$target_objects" != "0" ]]; then printf 'restore target must be an empty database\n' >&2; exit 1; fi
actual_dir="$(mktemp -d)"
trap 'rm -rf "$actual_dir"' EXIT
case "$backup_file" in
  *.age)
    : "${RESTORE_AGE_IDENTITY_FILE:?the offline age private key file is required for an encrypted archive}"
    command -v age >/dev/null 2>&1 || { printf 'the age tool is required for an encrypted archive\n' >&2; exit 1; }
    ;;
  *)
    [[ "${RESTORE_ALLOW_UNENCRYPTED:-}" == true ]] || { printf 'this archive is not encrypted; set RESTORE_ALLOW_UNENCRYPTED=true if that is expected\n' >&2; exit 1; }
    ;;
esac
# Production archives hold customer data, so the decrypted copy is only ever
# passed along a pipe and never written to disk.
read_archive() {
  case "$backup_file" in
    *.gz.age) age --decrypt --identity "$RESTORE_AGE_IDENTITY_FILE" -- "$backup_file" | gzip -dc ;;
    *.age) age --decrypt --identity "$RESTORE_AGE_IDENTITY_FILE" -- "$backup_file" ;;
    *.gz) gzip -dc -- "$backup_file" ;;
    *) cat -- "$backup_file" ;;
  esac
}
role_admin_url="${RESTORE_ROLE_ADMIN_URL:-$RESTORE_DATABASE_URL}"
# The archive names these roles in its grants. Create them without any rights,
# so that a new server can be used; the archive must supply the rights itself.
# Only the backup role reads past row-level security, as in every environment.
pg_with_url "$role_admin_url" psql -XAtq -v ON_ERROR_STOP=1 <<'SQL'
SELECT format('CREATE ROLE %I NOLOGIN%s', name, CASE WHEN name = 'kredit_backup' THEN ' BYPASSRLS' ELSE '' END)
FROM unnest(ARRAY['kredit_app','kredit_worker','kredit_migrator','kredit_backup']) AS name
WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = name)
\gexec
SQL
printf 'restoring into the explicitly configured empty target...\n'
# Preserve archived grants/revocations. Legacy ACL-stripped archives fail the
# source security comparison. One transaction: a failed restore leaves nothing.
read_archive | pg_with_url "$RESTORE_DATABASE_URL" pg_restore --exit-on-error --single-transaction --no-owner
# Compare before roles.sql runs, because it would repair missing grants and hide
# an archive that lost them.
DATABASE_URL="$RESTORE_DATABASE_URL" python3 "$drill_root/scripts/recovery_fingerprint.py" capture "$actual_dir/restored.json" --quiesced
python3 "$drill_root/scripts/recovery_fingerprint.py" compare "$RESTORE_EXPECTED_FINGERPRINT" "$actual_dir/restored.json"
pg_with_url "$role_admin_url" psql -Xq -v ON_ERROR_STOP=1 -f "$drill_root/infra/postgres/roles.sql"
runtime_grants="$(pg_with_url "$RESTORE_DATABASE_URL" psql -XAt -v ON_ERROR_STOP=1 -c "SELECT has_schema_privilege('kredit_app','app','USAGE') AND has_table_privilege('kredit_app','app.idempotency_records','SELECT,INSERT,UPDATE') AND NOT has_table_privilege('kredit_app','app.idempotency_records','DELETE') AND has_function_privilege('kredit_app','app.delete_expired_idempotency_record(text,text)','EXECUTE') AND has_schema_privilege('kredit_worker','jobs','USAGE');")"
[[ "$runtime_grants" == "t" ]] || { printf 'restored runtime grants are incomplete\n' >&2; exit 1; }
# The full reviewed inventories describe this source tree's schema only.
restored_version="$(pg_with_url "$RESTORE_DATABASE_URL" psql -XAt -v ON_ERROR_STOP=1 -c 'SELECT max(version_id) FROM public.goose_db_version WHERE is_applied')"
newest_file="$(basename "$(find "$drill_root/db/migrations" -name '[0-9]*.sql' | sort | tail -n 1)")"
if [[ "$restored_version" == "$((10#${newest_file%%_*}))" ]]; then
  DATABASE_URL="$RESTORE_DATABASE_URL" bash "$drill_root/scripts/db-grant-check.sh"
  DATABASE_URL="$RESTORE_DATABASE_URL" bash "$drill_root/scripts/rls-policy-shape-check.sh"
else
  printf 'full grant and policy review skipped: the archive is at migration %s, this source at %s\n' "$restored_version" "${newest_file%%_*}"
fi
printf 'runtime_grants=passed\n'
printf 'restore_drill=passed (isolated logical recovery; not production/PITR certification)\n'
