#!/usr/bin/env bash
set -euo pipefail
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$root_dir/scripts/pg-url.sh"

export GOCACHE="${GOCACHE:-$PWD/.tmp/go-cache}"
mkdir -p "$GOCACHE"

if [[ -z "${DATABASE_URL:-}" ]]; then
	printf '%s\n' 'DATABASE_URL is required for integration tests.' >&2
	exit 1
fi

# Preserve the application connection before replacing DATABASE_URL with the
# fixture owner. Check every required connection before seed or test writes.
if [[ -z "${APP_DATABASE_URL:-}" && -n "${DATABASE_DIRECT_URL:-}" && "$DATABASE_URL" != "$DATABASE_DIRECT_URL" ]]; then
	export APP_DATABASE_URL="$DATABASE_URL"
fi
: "${APP_DATABASE_URL:?APP_DATABASE_URL must point to the restricted application login for the isolated test database}"
: "${RIVER_DATABASE_URL:?RIVER_DATABASE_URL must point to the restricted worker login for the isolated test database}"

# Keep legacy fixture names on the same restricted connections. Without these
# aliases older tests silently fall back to the privileged setup connection.
export KREDIT_TEST_APP_DATABASE_URL="$APP_DATABASE_URL"
export KREDIT_TEST_WORKER_DATABASE_URL="$RIVER_DATABASE_URL"

# Integration setup and cleanup deliberately use the migration/test owner.
# Individual authorization tests enter the restricted runtime roles themselves.
export DATABASE_URL="${TEST_DATABASE_URL:-${DATABASE_DIRECT_URL:-$DATABASE_URL}}"

# These tests write and delete freely. Refuse anything but a local or named test
# server, and refuse runtime connections that would bypass row-level security.
case "${APP_ENV:-test}" in
  development|test) ;;
  *) printf 'Integration tests require APP_ENV=development or APP_ENV=test.\n' >&2; exit 1 ;;
esac
for url in "$DATABASE_URL" "$APP_DATABASE_URL" "$RIVER_DATABASE_URL"; do
  pg_require_local "$url" 'The integration test suite'
done
for name in APP_DATABASE_URL RIVER_DATABASE_URL; do
  if [[ "$(pg_with_url "${!name}" psql -XAt -v ON_ERROR_STOP=1 -c "SELECT NOT (rolsuper OR rolbypassrls OR pg_has_role(oid, (SELECT nspowner FROM pg_namespace WHERE nspname = 'app'), 'MEMBER')) FROM pg_roles WHERE rolname = current_user")" != t ]]; then
    printf '%s must use a restricted runtime login, not the database owner.\n' "$name" >&2
    exit 1
  fi
done

# Several cross-domain assertions intentionally use the deterministic
# acceptance fixtures. Seeding here also verifies that a fresh migrated
# database can be prepared twice without duplicate records. The seed command
# insists on an explicit development environment; the checks above ran first.
APP_ENV=development go run ./cmd/seed
APP_ENV=development go run ./cmd/seed

# Database packages share the same acceptance fixtures. Serial package
# execution prevents one package's cleanup from racing another package while
# still exercising every PostgreSQL adapter, not a hand-maintained subset.
# Include integration-tagged tests inside internal packages as well as the
# cross-domain tests. Omitting the tag here silently drops auth/audit regressions.
KREDIT_INTEGRATION=1 go test -p 1 -tags=integration ./...
