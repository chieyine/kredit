#!/usr/bin/env bash
set -euo pipefail

# Inventory outbound references in production source. This is a conservative static
# check, not a proof of every dynamically configured outbound destination.
# Negative authorization tests must not become registered production processors.
root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"
register="docs/compliance/sub-processors.md"
[[ -s "$register" ]] || { printf 'sub-processor register is missing: %s\n' "$register" >&2; exit 1; }
[[ -d internal && -d cmd ]] || { printf 'production source directories are missing\n' >&2; exit 1; }

# Reserved/test domains and owned services are not third-party processors.
# The exact documentation hosts below appear in explanatory source comments;
# api.paystack.co and the other actual API hosts are NOT exempt.
ignore='(^|\.)(example|test|invalid|localhost)$|(^|\.)example\.(com|net|org)$|(^|\.)kredit\.(ng|test)$|^(localhost|opentelemetry\.io|docs\.mono\.co|developer\.flutterwave\.com|paystack\.com)$'
# Web pages also contain links that a person follows and format identifiers that
# are never fetched. No customer data is sent to these exact hosts.
web_ignore="$ignore"'|^(schema\.org|www\.w3\.org|www\.sitemaps\.org|www\.ndpc\.gov\.ng|fccpc\.gov\.ng|support\.paystack\.com|quickbooks\.intuit\.com|nibss-plc\.com\.ng|invoice\.ng|wa\.me)$'
raw="$(mktemp)"
trap 'rm -f "$raw"' EXIT
# scan <host pattern to ignore> <grep arguments...>
scan() {
  local ignored="$1" status=0; shift
  grep -rhoE 'https?://[a-zA-Z0-9.-]+\.[a-zA-Z0-9]{1,}' "$@" > "$raw" || status=$?
  # grep status 1 means no matches; every actual read/tool error fails closed.
  if [[ "$status" -gt 1 ]]; then
    printf 'Unable to inspect production outbound references.\n' >&2
    exit "$status"
  fi
  while IFS= read -r host; do
    [[ -n "$host" ]] && hosts+=("$host")
  done < <(sed -E 's|https?://||' "$raw" | tr '[:upper:]' '[:lower:]' | sort -u | grep -Ev "$ignored|^127(\.[0-9]+){3}\$" || true)
}
hosts=()
scan "$ignore" --include='*.go' --exclude='*_test.go' internal cmd
if [[ -d web/src ]]; then
  scan "$web_ignore" --include='*.ts' --include='*.js' --include='*.svelte' --exclude='*.test.*' --exclude='*.spec.*' web/src
fi
# A host counts as declared only in the first column of the register's own table,
# in a row that also names the processor, the data sent and the transfer basis.
# A mention elsewhere, such as a note that a host is banned, does not count.
declared="$(awk -F'|' '
  /^## / { exit }
  /^\|/ && NF >= 8 {
    complete = 1
    for (i = 2; i <= 7; i++) { cell = $i; gsub(/[ \t-]/, "", cell); if (cell == "") complete = 0 }
    if (complete) { n = split($2, part, "`"); for (i = 2; i <= n; i += 2) print tolower(part[i]) }
  }
' "$register")"
missing=0
for host in ${hosts[@]+"${hosts[@]}"}; do
  if ! grep -Fxq -- "$host" <<<"$declared"; then
    printf 'undeclared outbound host: %s\n' "$host" >&2
    printf '  record its processor, data sent and transfer evidence in %s\n' "$register" >&2
    missing=$((missing + 1))
  fi
done
if [[ "$missing" -ne 0 ]]; then
  printf 'Sub-processor check failed with %d undeclared host(s).\n' "$missing" >&2
  exit 1
fi
printf 'Sub-processor register covers outbound references in the production Go and web source (%d checked; test files excluded).\n' "${#hosts[@]}"
