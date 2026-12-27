#!/usr/bin/env bash
set -euo pipefail
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Scan the whole repository wherever this is started from.
cd "$root_dir"
output_file=''
trap '[[ -z "$output_file" ]] || rm -f "$output_file"' EXIT

export GOCACHE="${GOCACHE:-$PWD/.tmp/go-cache}"
mkdir -p "$GOCACHE"
export XDG_CACHE_HOME="${XDG_CACHE_HOME:-$PWD/.tmp/cache}"
mkdir -p "$XDG_CACHE_HOME"

SECURITY_STRICT="${SECURITY_STRICT:-0}"

# Go-installed scanners commonly live in GOPATH/bin, which is not always on
# PATH in desktop shells or minimal CI runners.
if command -v go >/dev/null 2>&1; then
  gobin="$(go env GOPATH 2>/dev/null)/bin"
  if [[ -d "$gobin" ]]; then
    PATH="$gobin:$PATH"
    export PATH
  fi
fi

run_scanner() {
	local name="$1"
	shift
	if command -v "$name" >/dev/null 2>&1; then
		output_file="$(mktemp)"
		if "$@" >"$output_file" 2>&1; then
			cat "$output_file"
			rm -f "$output_file"
			return
		fi
		# A scanner compiled with an older Go patch release cannot analyze a
		# newer module. Treat that as an unavailable tool in best-effort local
		# checks, while the strict release gate still fails closed.
		if [[ "$SECURITY_STRICT" != "1" ]] && grep -q -E 'Staticcheck was built with|module requires at least go' "$output_file"; then
			printf '%s\n' "$name is incompatible with the active Go toolchain; scan skipped (set SECURITY_STRICT=1 to fail closed)."
			rm -f "$output_file"
			return
		fi
		cat "$output_file" >&2
		rm -f "$output_file"
		return 1
	fi
	if [[ "$SECURITY_STRICT" == "1" ]]; then
		printf '%s\n' "$name is required when SECURITY_STRICT=1." >&2
		exit 1
	fi
	printf '%s\n' "$name is not installed; scan skipped (set SECURITY_STRICT=1 to fail closed)."
}

go vet ./...

run_scanner govulncheck govulncheck ./...

# Generated sqlc files are historical generated artifacts and are not an
# appropriate source for credential-pattern findings. The remaining exclusions
# are narrow, reviewed scanner exceptions rather than global rule disables:
# - auth/store.go G115 serializes the low byte of a monotonically shifted TOTP
#   counter; G505 is HMAC-SHA1 required for broad RFC 6238 authenticator
#   compatibility, not password hashing or a signature primitive.
# - auth_handlers.go G124 flags the intentionally browser-readable CSRF cookie
#   and cannot infer that Secure=true outside development. The session cookie
#   remains HttpOnly and both cookies are SameSite=Lax.
# - the G705 paths write attachment/plain-text responses with explicit safe
#   Content-Types; none of those bytes are rendered as HTML by Kredit.
GOSEC_PATH_EXCLUSIONS='internal/auth/store.go:G115,G505;internal/web/auth_handlers.go:G124;internal/web/user_control_handlers.go:G705;internal/web/reports_handlers.go:G705;internal/web/credit_handlers.go:G705'
run_scanner gosec gosec -exclude-generated --exclude-rules="$GOSEC_PATH_EXCLUSIONS" ./...

run_scanner staticcheck staticcheck ./...
run_scanner osv-scanner osv-scanner scan source -r .
# The shared wrapper excludes only the ignored build cache and rejects tracked
# files there; it retains Trivy's explicit nonzero exit status for findings.
run_scanner trivy bash "$root_dir/scripts/trivy-source-scan.sh"

# Private keys of every common format, and the live-key formats of the services
# this product uses. Synthetic test keys use other prefixes.
secret_pattern='(BEGIN ([A-Z]+ )*PRIVATE KEY( BLOCK)?-----|AKIA[0-9A-Z]{16}|(sk|rk)_live_[0-9A-Za-z]{16,}|live_sk_[0-9A-Za-z]{16,}|gh[pousr]_[0-9A-Za-z]{36}|github_pat_[0-9A-Za-z_]{40,}|AIza[0-9A-Za-z_-]{35}|xox[abprs]-[0-9A-Za-z-]{20,}|AGE-SECRET-KEY-1[0-9A-Z]{50,}|password[[:space:]]*=[[:space:]]*("[^"$]+"|'"'"'[^'"'"'$]+'"'"'))'
# Look at the files Git tracks or would add. Ignored local files, such as
# deployment keys under ssh/, are not part of the repository; a key file that is
# tracked must be found whatever its name.
files="$(mktemp)"; output_file="$(mktemp)"
trap 'rm -f "$output_file" "$files"' EXIT
git ls-files -z --cached --others --exclude-standard -- . ':(exclude)README.md' ':(exclude)IMPLEMENTATION_PLAN.md' ':(exclude)*.lock' ':(exclude)pnpm-lock.yaml' > "$files"
[[ -s "$files" ]] || { printf 'No repository files were found to scan for secrets.\n' >&2; exit 1; }
# grep: 0 means a match, 1 means none, anything else means it could not look.
# xargs hides that status, so collect the errors separately.
while IFS= read -r -d '' file; do [[ -f "$file" && ! -L "$file" ]] && printf '%s\0' "$file"; done < "$files" > "$output_file"
mv "$output_file" "$files"; output_file="$(mktemp)"
# The exact dummy values in the tests and archived evidence are not credentials.
# Only these whole values are ignored; anything longer or different still fails.
known_dummies='^(sk_live_(verysecretkey1234|1234567890abcdef)|live_sk_(another)?0123456789abcdef0123456789(abcdef)?)$'
errors="$(LC_ALL=C xargs -0 grep -IHoE -e "$secret_pattern" -- < "$files" 2>&1 >"$output_file" || true)"
if [[ -n "$errors" ]]; then
	printf 'The secret scan could not read every file:\n%s\n' "$errors" >&2
	exit 1
fi
# Print only where a match is, never the value itself.
findings="$(KNOWN="$known_dummies" awk '{ value = $0; sub(/^[^:]*:/, "", value); if (value !~ ENVIRON["KNOWN"]) { sub(/:.*/, ""); print } }' "$output_file" | sort -u)"
if [[ -n "$findings" ]]; then
	printf 'Potential secret material found in:\n%s\n' "$findings" >&2
	exit 1
fi
