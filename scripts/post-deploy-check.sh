#!/usr/bin/env bash
set -euo pipefail

: "${BASE_URL:?Set BASE_URL to the production HTTPS origin.}"
: "${LEGAL_ENTITY_NAME:?Set LEGAL_ENTITY_NAME to the approved public operator name.}"

if [[ ! "$BASE_URL" =~ ^https:// ]] || [[ "$BASE_URL" =~ (localhost|127\.0\.0\.1|\[::1\]) ]]; then
	printf 'BASE_URL must be a non-local HTTPS origin.\n' >&2
	exit 1
fi

check_dir="$(mktemp -d)"
trap 'rm -rf "$check_dir"' EXIT

fetch() {
	local path="$1"
	local name="$2"
	local status
	status="$(curl --fail --silent --show-error --max-time 20 \
		--dump-header "$check_dir/$name.headers" \
		--output "$check_dir/$name.body" \
		--write-out '%{http_code}' "${BASE_URL%/}$path")"
	if [[ "$status" != "200" ]]; then
		printf 'Expected HTTP 200 for %s; received %s. Use the canonical production origin.\n' "$path" "$status" >&2
		exit 1
	fi
}

fetch / home
fetch /legal/privacy privacy
fetch /legal/terms terms
fetch /robots.txt robots
fetch /sitemap.xml sitemap

for header in 'strict-transport-security:' 'x-content-type-options: nosniff' 'x-frame-options: DENY'; do
	if ! grep -qiF "$header" "$check_dir/home.headers"; then
		printf 'Missing production response header: %s\n' "$header" >&2
		exit 1
	fi
done

for document in privacy terms; do
	if grep -qiF 'Complete pre-launch draft' "$check_dir/$document.body"; then
		printf '%s still shows pre-launch legal wording.\n' "$document" >&2
		exit 1
	fi
	if ! grep -qF "$LEGAL_ENTITY_NAME" "$check_dir/$document.body"; then
		printf '%s does not show the approved legal entity.\n' "$document" >&2
		exit 1
	fi
done

grep -qF 'Sitemap:' "$check_dir/robots.body"
grep -qF '<urlset' "$check_dir/sitemap.body"

if [[ -n "${API_URL:-}" ]]; then
	if [[ ! "$API_URL" =~ ^https:// ]] || [[ "$API_URL" =~ (localhost|127\.0\.0\.1|\[::1\]) ]]; then
		printf 'API_URL must be a non-local HTTPS origin.\n' >&2
		exit 1
	fi
	# healthz answers whenever the process runs. readyz also proves the database
	# and every configured provider.
	api_status="$(curl --silent --show-error --max-time 15 --output /dev/null --write-out '%{http_code}' "$API_URL/api/v1/readyz" || true)"
	if [[ "$api_status" != 200 ]]; then
		printf 'API readiness check failed on %s with status %s\n' "$API_URL" "$api_status" >&2
		exit 1
	fi
	printf 'API readiness check passed on %s.\n' "$API_URL"
fi

printf 'Post-deployment check passed for %s.\n' "$BASE_URL"
