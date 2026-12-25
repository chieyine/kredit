#!/usr/bin/env bash
set -euo pipefail

export GOCACHE="${GOCACHE:-$PWD/.tmp/go-cache}"
export CI="${CI:-true}"
mkdir -p "$GOCACHE"

if [[ "${CI_REQUIRE_DATABASE:-0}" == "1" ]]; then
  : "${DATABASE_URL:?Required database integration configuration is missing}"
  : "${APP_DATABASE_URL:?Required application-role database configuration is missing}"
  : "${RIVER_DATABASE_URL:?Required worker-role database configuration is missing}"
fi

bash scripts/api-lint.sh
bash scripts/phase6-governance-test.sh
python3 scripts/phase6-context-audit.py
bash scripts/readme-conformance.sh
bash scripts/sub-processor-check-test.sh
bash scripts/sub-processor-check.sh
bash scripts/implementation-plan-conformance-test.sh
bash scripts/load-env-test.sh
bash scripts/deploy-gate-test.sh
pnpm run audit
go test ./...
go test -race ./internal/collections ./internal/credit ./internal/payments ./internal/reports
# lint.sh runs gofmt, go vet and golangci-lint, and fails closed when the linter
# is missing. Calling it here is what makes .golangci.yml enforceable.
bash scripts/lint.sh
bash scripts/security.sh
# A mutable action tag or image tag is not a pin; this ratchets the list down.
bash scripts/supply-chain-pin-check.sh

if [[ ! -d web/node_modules ]]; then
	printf '%s\n' 'Frontend dependencies are not installed.' >&2
	exit 1
fi
# The Go side has been gated by gofmt, go vet and golangci-lint from the start.
# The frontend had only a type check, so nothing caught dead bindings, loose
# equality or formatting drift across 10k lines of Svelte. eslint fails the
# build on errors; its remaining warnings are a tracked backlog, not a gate.
pnpm --dir web lint
pnpm --dir web check
pnpm --dir web build
pnpm --dir web test

if [[ -n "${DATABASE_URL:-}" ]]; then
	bash scripts/test-integration.sh
	bash scripts/data-inventory-check.sh
	bash scripts/rls-policy-shape-check.sh
	bash scripts/db-grant-check.sh
fi
