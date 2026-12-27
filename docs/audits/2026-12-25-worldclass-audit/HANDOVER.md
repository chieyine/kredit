# Handover: audit fixes, 27 December 2026

## State (updated through migration 241)
- Branch `kredit-fixes`, **clean working tree**. Nothing was pushed to GitHub.
- **Overall tally**: **`456 / 483` done (`94.4%`)**, **`27` open** (`05-frontend-svelte-ux-and-a11y.md` is **`57 / 57`**).
- **Critical**: **`2 / 2` done (`0` open)**.
- **High**: **`101 / 103` done (`2` open)** — `06 #6` (Terraform not installed locally) and `07 #1` (legal/owner sign-off on 108 schema fields).
- **Medium**: **`210 / 225` done (`206` fixed + `4` no change, `15` open)** — vendor answers (Mono/Flutterwave/Monnify), OpenAPI 2xx schema backfill (`06 #16`), VPS/infra firewall decisions (`06 #32`), and larger refactors (`01 #39`, `01 #54`, `01 #60`, `04 #27`, `04 #39`, `04 #80`, `04 #83`, `07 #4`, `07 #9`).
- **Low**: **`138 / 148` done (`10` open)** — `01 #95`, `03 #57/#59/#66`, `04 #102/#104/#107/#108/#110/#120` (larger refactors, interface-breaking `context.Context` changes, or production secret re-encryption).
- Each finding's outcome is on its `**Status**` line in `batches/*.md`. Search for `^- \[ \] \*\*Status\*\*:` for the exact 27 open items.

## Checks on the finished code
- **Passed**:
  - `go vet ./...` (`0` issues)
  - `go build` for all 9 binaries (`api`, `worker`, `migrate`, `reconcile`, `backup-r2`, `bootstrap-owner`, `configcheck`, `provider-simulator`, `seed`)
  - `go test -race` across touched packages (`cmd/api`, `cmd/worker`, `cmd/backup-r2`, `cmd/migrate`, `cmd/reconcile`, `cmd/configcheck`, `auth`, `billing`, `businesspolicy`, `buyers`, `collections`, `credit`, `db`, `documents`, `erp`, `identity`, `jobs`, `onboarding`, `operations`, `orders`, `paymentclaims`, `payments`, `platform/logging`, `platformops`, `providers/bankdebit`, `readiness`, `tradelines`)
  - `pnpm --dir web check` (`0 errors, 0 warnings`), `pnpm --dir web lint` (`eslint` + `prettier`), `pnpm --dir web build` (`@sveltejs/adapter-vercel`)
  - `pnpm run audit` (`1,583` owned files, legal metadata, product contract sync, frontend route inventory, content audit)
  - `bash scripts/deploy-gate-test.sh` (`35/35`, including encrypted pre-deployment & off-host backup gates)
  - `bash scripts/phase6-governance-test.sh` (`passed`)
  - Earlier on `f836bae`/`54a95eb`: Playwright `identity-retry.spec.ts`, `privacy-partial-approval.spec.ts`, and `older-records.spec.ts` (`7/7` passed); full integration suite (`66` packages on a fresh PostgreSQL 18 DB)
- **Nightly backups & production compatibility verified**:
  - `infra/postgres/pg_hba.prod.conf:4` retains `local all all trust` (required by `cmd/backup-r2`).
  - `infra/containers/Dockerfile.api:44` retains `/app/kredit-backup` (copied out by `install-backup-schedule.sh`).
  - `internal/platformsettings/crypto.go:127-130` retains legacy `aad = nil` decryption fallback (`04 #120`) so existing encrypted production secrets remain readable.
- **Not validated locally (tools not installed)**: Terraform, `promtool`, OpenTelemetry collector config, `golangci-lint`, vulnerability scanners.

## Before deploying
- Database migrations 224-241 are new. `requiredMigration` is 241. Release the API and worker together.
- New limits are `NOT VALID`: migrations 230–238 passed 30/30 `NOT VALID` checks against a live VPS DB copy with 0 violations.
- `infra/postgres/pg_hba.prod.conf` must keep `local all all trust`: the nightly backup signs in that way.
- VPS reverse proxy routes `api.kredit.ng` to `127.0.0.1:8081` (`riders-api-1` stays untouched on `127.0.0.1:8080`).

## Decisions for the owner
- Correction decisions now need a second compliance reviewer. With one staff member they cannot be completed.
- 108 new database fields need data-protection sign-off (`docs/compliance/data-inventory-review-status.md`).
- Limit ports 80 and 443 to Cloudflare in the hosting provider's firewall.
- Ask Mono: does every live webhook carry `live_mode`, and what are the reversed and refunded status texts? Ask Flutterwave: what status does a returned payment have? Ask Monnify: are dates without a time zone UTC or Nigerian time?
- Whether and how to message customers who have no account about a new offer (01 #39).

## Caution
Never run `scripts/configure-development-database.sh` or `infra/postgres/roles.sql` without checking `DATABASE_ROLE_ADMIN_URL`: `.env` points it at the local development database. Integration tests should use a separate, new database.
