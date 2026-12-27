#!/usr/bin/env bash
set -euo pipefail
umask 077
source "$(dirname "${BASH_SOURCE[0]}")/pg-url.sh"

backup_database_url="${BACKUP_DATABASE_URL:-${DATABASE_DIRECT_URL:-${DATABASE_URL:-}}}"
: "${backup_database_url:?BACKUP_DATABASE_URL, DATABASE_DIRECT_URL, or DATABASE_URL is required}"
backup_dir="${BACKUP_DIR:-$PWD/.tmp/backups}"
mkdir -p "$backup_dir"
timestamp="$(date -u +%Y%m%dT%H%M%SZ)"
# BSD and GNU mktemp both randomize a template ending in XXXXXX.
# Keep the archive extension inside a private, uniquely allocated directory.
archive_dir="$(mktemp -d "$backup_dir/kredit-$timestamp-XXXXXX")"
output="$archive_dir/backup.dump"
# Retain object ACLs, especially revoked PUBLIC access on SECURITY DEFINER
# functions. Restoring an ACL-stripped archive can silently restore defaults.
# The destination must have the same named roles provisioned before restore.
# Runtime RLS-scoped credentials cannot produce a complete backup.
dump_args=(--format=custom --no-owner --file="$output")
if [[ -n "${BACKUP_DATABASE_ROLE:-}" ]]; then dump_args+=(--role="$BACKUP_DATABASE_ROLE"); fi
pg_with_url "$backup_database_url" pg_dump "${dump_args[@]}"
chmod 600 "$output"
# Decode the entire archive without connecting to or restoring a database.
# A readable table of contents alone cannot detect a truncated data block.
pg_restore --list "$output" > "$archive_dir/contents.list"
pg_restore --file=/dev/null "$output"
artifact="$output"
if [[ -n "${BACKUP_AGE_RECIPIENT:-}" ]]; then
  command -v age >/dev/null 2>&1 || { printf '%s\n' 'age is required when BACKUP_AGE_RECIPIENT is set.' >&2; exit 1; }
  age -r "$BACKUP_AGE_RECIPIENT" -o "$output.age" "$output"
  chmod 600 "$output.age"
  rm -f "$output"
  artifact="$output.age"
fi
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum "$artifact" > "$artifact.sha256"
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 "$artifact" > "$artifact.sha256"
else
  printf '%s\n' 'sha256sum or shasum is required to write backup integrity evidence.' >&2
  exit 1
fi
chmod 600 "$artifact.sha256"
retention_days="${BACKUP_RETENTION_DAYS:-30}"
if [[ "$retention_days" =~ ^[0-9]+$ ]] && (( retention_days > 0 )); then
  find "$backup_dir" -mindepth 1 -maxdepth 1 -type d -name 'kredit-*' -mtime "+$retention_days" -exec rm -rf {} +
fi
printf 'backup=%s\n' "$artifact"
printf 'checksum=%s\n' "$artifact.sha256"
