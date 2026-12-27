#!/usr/bin/env bash
set -euo pipefail

root_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root_dir"

if [[ -d web/node_modules ]] && pnpm --dir web exec playwright --version >/dev/null 2>&1; then
  pnpm --dir web exec playwright test
else
	printf '%s\n' 'Playwright dependencies are not installed.' >&2
	exit 1
fi
