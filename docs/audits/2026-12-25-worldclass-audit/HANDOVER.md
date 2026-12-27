# Handover: audit fixes, 27 December 2026

## State
- Branch `kredit-fixes`. About 367 changed or new files, **all uncommitted**. Nothing was pushed or deployed. Commit first, so the work cannot be lost.
- High findings: 35 of 37 closed earlier. Still open: 06 #6 (network policies need Terraform validation) and 07 #1.
- Medium findings: 225 reviewed. 206 fixed, 4 needed no change, 15 open.
- Low findings: 148, not started.
- Each finding's outcome is on its `**Status**` line in `batches/*.md`. Search for `**Status**: open` (open, with the reason) and `pending fix` (not started).

## Checks on the finished code
- Passed: Go build and vet, the full integration suite (66 packages on a new PostgreSQL 18 database), web lint and type check, repository, contract, route and content audits, and the offline script tests.
- **Not finished: the full Playwright suite on the combined code.** Earlier runs passed 38 of 45 files before the last changes. After the list-paging change, four tests failed in `web/tests/identity-retry.spec.ts` and `web/tests/privacy-partial-approval.spec.ts`. That test data and the privacy page were then changed, but the tests were not run again.
- Not run on the combined code: grant and row-rule checks against migrations 236-238, `go test -race ./...`, `golangci-lint`, `scripts/deploy-gate-test.sh`, the restore drill, web production build.
- Never validated, because the tools are not installed here: Terraform, promtool alert rules, the OpenTelemetry collector file, vulnerability scanners. `setup-vps.sh` and `refresh-cloudflare-ranges.sh` were only checked for syntax.

## Next steps, in order
1. Commit.
2. Run Playwright: `cd web && npm test`, starting with `identity-retry`, `privacy-partial-approval` and the new `older-records`. Look first at the voice-note, privacy, consent, recovery and identity list changes ("Show older" paging).
3. Read `db/migrations/238_finish_mandate_changes.sql`, `internal/web/mandate_handlers.go`, `internal/web/meta_handlers.go` and the voice-note job in `internal/jobs/client.go`. Their author was stopped before its own final check; their integration tests pass.
4. Run the other checks listed above, then push and wait for CI. CI on `main` was already failing on 26 December.
5. Work through the 15 open Mediums, then the 148 Lows.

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
