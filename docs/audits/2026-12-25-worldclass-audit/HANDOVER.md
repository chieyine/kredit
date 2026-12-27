# Handover: audit fixes, 27 December 2026

## State (updated at `60a4a49`)
- Branch `kredit-fixes` (`60a4a49`), **clean working tree**. Nothing was pushed to GitHub or deployed beyond `5085d34` (currently live on VPS `117.55.235.58`).
- **Overall tally**: **`425 / 483` done (`88.0%`)**, **`58` open** (`05-frontend-svelte-ux-and-a11y.md` is **`57 / 57`**).
- **Critical**: **`2 / 2` done (`0` open)**.
- **High**: **`101 / 103` done (`2` open)** — `06 #6` (Terraform not installed locally) and `07 #1` (legal/owner sign-off on 108 schema fields).
- **Medium**: **`210 / 225` done (`206` fixed + `4` no change, `15` open)** — vendor answers, OpenAPI 2xx schema backfill, VPS/infra decisions, and larger refactors.
- **Low**: **Low Waves 1–35 committed** (`41` Low findings remain open, including forward SQL migrations `03 #54`–`#66` and `04 #93`).
- Each finding's outcome is on its `**Status**` line in `batches/*.md`. Search for `^- \[ \] \*\*Status\*\*:` for the exact 58 open items.

## Checks on the finished code (`60a4a49`)
- **Passed**:
  - `go vet ./...` (`0` issues)
  - `go build` for all 9 binaries (`api`, `worker`, `migrate`, `reconcile`, `backup-r2`, `bootstrap-owner`, `configcheck`, `provider-simulator`, `seed`)
  - `go test -race` across 17 touched packages (`cmd/api`, `cmd/worker`, `documents`, `orders`, `billing`, `collections`, `providers/bankdebit`, `platformops`, `businesspolicy`, `operations`, `readiness`, `tradelines`, `jobs`, `payments`, `erp`, `platform/logging`, `credit`)
  - `pnpm --dir web check` (`0 errors, 0 warnings`), `pnpm --dir web lint` (`eslint` + `prettier`), `pnpm --dir web build` (`@sveltejs/adapter-vercel`, `28.29s`)
  - `pnpm run audit` (`1,580` owned files, legal metadata, product contract sync, frontend route inventory, content audit)
  - `bash scripts/deploy-gate-test.sh` (`35/35`, including encrypted pre-deployment & off-host backup gates)
  - `bash scripts/phase6-governance-test.sh` (`passed`)
  - Earlier on `f836bae`/`54a95eb`: Playwright `identity-retry.spec.ts`, `privacy-partial-approval.spec.ts`, and `older-records.spec.ts` (`7/7` passed); full integration suite (`66` packages on a fresh PostgreSQL 18 DB)
- **Nightly backups & production compatibility verified**:
  - `infra/postgres/pg_hba.prod.conf:4` retains `local all all trust` (required by `cmd/backup-r2`).
  - `infra/containers/Dockerfile.api:44` retains `/app/kredit-backup` (copied out by `install-backup-schedule.sh`).
  - `internal/platformsettings/crypto.go:127-130` retains legacy `aad = nil` decryption fallback (`04 #120`) so existing encrypted production secrets remain readable.
- **Not validated locally (tools not installed)**: Terraform, `promtool`, OpenTelemetry collector config, `golangci-lint`, vulnerability scanners.

## Next steps, in order
1. Decide whether to deploy `kredit-fixes` (`60a4a49`, migrations `230`–`238`, dry-run on a temp DB copy first) to the VPS or push to GitHub.
2. Answer the owner/vendor decisions below (Mono/Flutterwave/Monnify, data-protection sign-off, Cloudflare firewall).
3. Tackle the remaining `41` Low items (`03 #54`–`#66` / `04 #93` forward SQL migrations require a fresh PostgreSQL dry-run).

## Before deploying
- Database migrations 224-238 are new. `requiredMigration` is 238. Release the API and worker together: older versions cannot run after 236 and 237.
- New limits are `NOT VALID`: migrating succeeds, but editing an old row that breaks one fails. Look for such rows in production first.
- The Flutterwave webhook secret and the Flutterwave and Monnify tokens must be at least 32 characters, and the live Mono key must start with `live_sk_`, or startup is refused.
- PostgreSQL and Caddy images are now pinned, so the first deploy may restart the database briefly.
- Deploys now also require the `terraform` CI check to pass.
- Alert rules need the scrape labels `job="kredit-api"` and `environment="production"`. Deploy the API before the rules.
- `infra/postgres/pg_hba.prod.conf` must keep `local all all trust`: the nightly backup signs in that way.

## Decisions for the owner
- Correction decisions now need a second compliance reviewer. With one staff member they cannot be completed.
- 108 new database fields need data-protection sign-off (`docs/compliance/data-inventory-review-status.md`).
- Limit ports 80 and 443 to Cloudflare in the hosting provider's firewall.
- Ask Mono: does every live webhook carry `live_mode`, and what are the reversed and refunded status texts? Ask Flutterwave: what status does a returned payment have? Ask Monnify: are dates without a time zone UTC or Nigerian time?
- Whether and how to message customers who have no account about a new offer (01 #39).

## Caution
Never run `scripts/configure-development-database.sh` or `infra/postgres/roles.sql` without checking `DATABASE_ROLE_ADMIN_URL`: `.env` points it at the local development database. Integration tests should use a separate, new database.
