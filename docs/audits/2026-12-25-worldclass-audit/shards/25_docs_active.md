# Audit Shard: `25_docs_active`

- **Wave**: 5
- **Base commit**: `dfc97d6`
- **Files in shard**: 182 (20678 lines)
- **Files inspected**: 182
- **Findings**: 7 (critical: 0, high: 3, medium: 2, low: 2)

## Summary

Completed an exhaustive, file-by-file audit of all 182 files in shard 25_docs_active at commit dfc97d6, verifying every finding against the live codebase and scripts. Found 3 high-severity governance/security baseline gaps (3 customer-data tables missing tenant RLS policies in rls-missing-tenant-policy-baseline.txt, 5 unpinned CI/container tags in supply-chain-unpinned-baseline.txt, and 87 pending schema fields/retention approvals in data-inventory-additions.json), 2 medium-severity documentation/code contradictions (stale migration numbers across runbooks vs requiredMigration=221 in persistence_contract.go, and stale sqlc/db/generated claims in IMPLEMENTATION_STATUS.md), and 2 low-severity operational/evidence gaps (unencrypted local VPS backups in backup-restore.md and incomplete race/Node-version evidence in launch-readiness/TEST-RESULTS.md).

## Findings

### 1. [HIGH] 87 schema fields and retention/lawful-basis registers remain pending legal and control review

- **File**: `docs/compliance/data-inventory-review-status.md` (lines `9-15`)
- **Category**: `Compliance & Privacy Governance`
- **Evidence**: docs/compliance/data-inventory-review-status.md:9-15 states 87 fields in docs/compliance/data-inventory-additions.json remain marked restricted_pending_review with lawful_basis=pending_legal_approval, retention=pending_approved_retention_schedule, and owner=accountable_owner_assignment_pending. docs/compliance/data-inventory.md:10-13 confirms lawful-basis and retention entries across data-inventory.tsv remain pending_legal_approval.
- **Impact**: Production launch remains blocked on NDPA lawful-basis, retention, and accountable-owner sign-off for 87 recently added fields and the broader retention register.
- **Recommendation**: Assign accountable owners, verify field-level encryption/RLS controls, and obtain Data Protection Lead sign-off for lawful bases and retention schedules before enabling production.

### 2. [HIGH] Customer-data tables in RLS baseline still lack row-level tenant policies

- **File**: `docs/compliance/rls-missing-tenant-policy-baseline.txt` (lines `12-23`)
- **Category**: `Tenant Isolation & RLS`
- **Evidence**: docs/compliance/rls-missing-tenant-policy-baseline.txt:16-23 lists app.operation_actions, app.provider_customer_bindings, and app.support_cases as customer-data tables with RLS enabled and tenant columns but no tenant policy (and lines 12-15 list 4 admin tables without has_admin_role() policies). Verified against scripts/rls-policy-shape-check.sh:73-97, which exempts these baseline tables from Gate 2.
- **Impact**: For these three customer-data tables, PostgreSQL enforces no row-level ownership boundary; any query omitting a WHERE clause or failing to scope by tenant can read or mutate cross-tenant customer records.
- **Recommendation**: Add tenant-scoped RLS policies (referencing app.current_organization_id() / app.current_user_id()) to app.operation_actions, app.provider_customer_bindings, and app.support_cases, add has_admin_role() policies to the four admin tables, and empty rls-missing-tenant-policy-baseline.txt.

### 3. [HIGH] CI actions and production container base images remain pinned by mutable tags

- **File**: `docs/compliance/supply-chain-unpinned-baseline.txt` (lines `7-11`)
- **Category**: `Infra / CI / Supply Chain`
- **Evidence**: docs/compliance/supply-chain-unpinned-baseline.txt:7-11 lists 5 mutable references: actions/setup-node@v4, pnpm/action-setup@v4, gcr.io/distroless/static-debian12:nonroot, golang:1.26.10-alpine, and node:24.20.0-alpine. Verified by running scripts/supply-chain-pin-check.sh, which confirmed all 5 remain unpinned.
- **Impact**: Mutable action tags and container image tags allow upstream tag re-pointing or compromised builds to enter CI and production API/worker/web container images without any change to this repository.
- **Recommendation**: Pin both GitHub Actions to 40-character commit SHAs and all three container base images to immutable @sha256: digests in .github/workflows/*.yml and infra/containers/Dockerfile.*, then remove them from supply-chain-unpinned-baseline.txt.

### 4. [MEDIUM] IMPLEMENTATION_STATUS.md still claims db/generated and sqlc are active despite ADR 0005 removal

- **File**: `IMPLEMENTATION_STATUS.md` (lines `374-376`)
- **Category**: `Docs & Runbook Contradictions`
- **Evidence**: IMPLEMENTATION_STATUS.md:374 states "SQLC generation now produces the checked db/generated package", contradicting docs/adr/0005-hand-written-http-and-sql.md:42-46 and the actual repository where db/generated and sqlc were removed.
- **Impact**: Misleads engineers and auditors into expecting sqlc-generated query bindings that no longer exist in the build or CI pipeline.
- **Recommendation**: Annotate or update the historical Priority 5/6 section in IMPLEMENTATION_STATUS.md to reference ADR 0005 so it does not contradict the current hand-written SQL architecture.

### 5. [MEDIUM] Multiple operational runbooks specify stale minimum migration versions contradicting persistence_contract.go (221)

- **File**: `docs/redesign/deployment-handoff.md` (lines `9-9`)
- **Category**: `Docs & Runbook Contradictions`
- **Evidence**: internal/db/persistence_contract.go:239 enforces `const requiredMigration = 221`, and docs/operations/production-cutover-runbook.md:14 states 221. However, docs/redesign/deployment-handoff.md:9 specifies 199; docs/runbooks/admin-workflows.md:55 specifies 148; docs/runbooks/business-settings.md:40 specifies 153; docs/release/audit-recovery-rollout.md:10 specifies 155-156; docs/operations/rls-phase2-completion.md:49-53 specifies 164; docs/runbooks/mono-sweep.md:15 specifies 153; and docs/operations/phase5-production-assurance.md:56 specifies 128.
- **Impact**: Operators following stale runbooks or handoff docs can deploy against an under-migrated schema, causing startup readiness failures or missing critical integrity/privacy migrations (213-221).
- **Recommendation**: Update all active deployment runbooks and handoff docs to reference docs/operations/production-cutover-runbook.md or derive the required schema version dynamically rather than hardcoding stale migration numbers.

### 6. [LOW] Launch-readiness evidence checkpoint ran on unsupported Node 24.11.0 with broken Go race instrumentation

- **File**: `docs/launch-readiness/TEST-RESULTS.md` (lines `3-25`)
- **Category**: `CI / Verification Hygiene`
- **Evidence**: docs/launch-readiness/TEST-RESULTS.md:3,25 and docs/launch-readiness/evidence/race.log:1-6 show local launch-readiness verification ran on Node 24.11.0 (below >=24.20.0 <25) and `go test -race` failed to compile (`runtime/race: package testmain: cannot find package`).
- **Impact**: The launch-readiness checkpoint lacks race-detector coverage on the modified financial packages and was not executed on the supported Node toolchain.
- **Recommendation**: Re-run the full Go race suite and Node >=24.20.0 web build/Playwright checks in a clean environment and update docs/launch-readiness/TEST-RESULTS.md before release.

### 7. [LOW] Local deployment backups on the VPS remain unencrypted on disk

- **File**: `docs/runbooks/backup-restore.md` (lines `17-17`)
- **Category**: `Infra / Backup Security`
- **Evidence**: docs/runbooks/backup-restore.md:17 states: "The backup that each deployment writes to /opt/kredit/backups stays on the server and is not encrypted."
- **Impact**: While off-host R2 backups are encrypted with age, unencrypted custom-format dumps stored on the VPS disk expose full customer PII, financial ledgers, and encrypted-at-rest secrets to anyone with host/snapshot access.
- **Recommendation**: Encrypt local deployment backups in /opt/kredit/backups using the same age public key (BACKUP_AGE_RECIPIENT) or stream directly to encrypted storage without leaving plaintext .dump files on disk.

## World-Class Recommendations

- Close the 3 remaining customer-data tables in docs/compliance/rls-missing-tenant-policy-baseline.txt (app.operation_actions, app.provider_customer_bindings, app.support_cases) with strict tenant RLS policies and add has_admin_role() policies to the 4 admin tables so Gate 2 reaches zero exceptions.
- Pin all remaining GitHub Actions and container base images in docs/compliance/supply-chain-unpinned-baseline.txt to immutable commit SHAs and sha256 digests so supply-chain-pin-check.sh enforces a zero-exception baseline.
- Eliminate hardcoded migration numbers across runbooks by referencing a single canonical source (internal/db/persistence_contract.go) or dynamically reading the latest migration in CI doc-drift checks.
- Encrypt deployment-time local backups under /opt/kredit/backups with age (matching cmd/backup-r2) so no plaintext PostgreSQL dump ever rests on the VPS filesystem.
- Complete the external release gates tracked in docs/product/open-questions.md, docs/compliance/dpia-trade-history-sharing.md, and docs/release/wave5-accessibility-evidence.md (especially CBN/NIBSS direct-debit scheme confirmation, NDPA lawful-basis/retention sign-off, and manual assistive-technology testing) before enabling live money movement.

## Files Assigned

- `CHANGELOG.md`
- `IMPLEMENTATION_PLAN.md`
- `IMPLEMENTATION_STATUS.md`
- `README.local.md`
- `README.md`
- `SECURITY.md`
- `docs/adr/0001-modular-monolith.md`
- `docs/adr/0002-financial-source-of-truth.md`
- `docs/adr/0003-provider-neutral-identity.md`
- `docs/adr/0004-mono-sweep-collection-boundary.md`
- `docs/adr/0005-hand-written-http-and-sql.md`
- `docs/adr/README.md`
- `docs/architecture/collection-provider-routing.md`
- `docs/architecture/collection-strategy.md`
- `docs/architecture/product-engineering-principles.md`
- `docs/compliance/README.md`
- `docs/compliance/data-inventory-additions.json`
- `docs/compliance/data-inventory-retired.tsv`
- `docs/compliance/data-inventory-review-status.md`
- `docs/compliance/data-inventory.md`
- `docs/compliance/data-inventory.tsv`
- `docs/compliance/dpia-trade-history-sharing.md`
- `docs/compliance/rls-missing-tenant-policy-baseline.txt`
- `docs/compliance/rls-permissive-baseline.txt`
- `docs/compliance/runtime-grant-inventory.txt`
- `docs/compliance/sub-processors.md`
- `docs/compliance/supply-chain-unpinned-baseline.txt`
- `docs/content/article-research-2026-09-04.csv`
- `docs/content/editorial-standard.md`
- `docs/content/search-research-2026-09-04.md`
- `docs/content/topic-backlog.md`
- `docs/data-map.md`
- `docs/launch-readiness/OPERATING-NOTES.md`
- `docs/launch-readiness/RESUME.md`
- `docs/launch-readiness/TEST-RESULTS.md`
- `docs/launch-readiness/baseline.txt`
- `docs/launch-readiness/changed-files.txt`
- `docs/launch-readiness/changes.patch`
- `docs/launch-readiness/evidence-manifest.json`
- `docs/launch-readiness/evidence/after-complaints.png`
- `docs/launch-readiness/evidence/after-home.png`
- `docs/launch-readiness/evidence/after-pricing.png`
- `docs/launch-readiness/evidence/after-privacy.png`
- `docs/launch-readiness/evidence/after-signin.png`
- `docs/launch-readiness/evidence/after-terms-mobile-closed.png`
- `docs/launch-readiness/evidence/after-terms-mobile-open.png`
- `docs/launch-readiness/evidence/after-terms.png`
- `docs/launch-readiness/evidence/all-go-final.log`
- `docs/launch-readiness/evidence/all-go-unsandboxed.log`
- `docs/launch-readiness/evidence/all-go.log`
- `docs/launch-readiness/evidence/api.log`
- `docs/launch-readiness/evidence/before-home.png`
- `docs/launch-readiness/evidence/before-pricing.png`
- `docs/launch-readiness/evidence/before-privacy.png`
- `docs/launch-readiness/evidence/before-signin.png`
- `docs/launch-readiness/evidence/before-terms.png`
- `docs/launch-readiness/evidence/browser-check.log`
- `docs/launch-readiness/evidence/crypto-test.log`
- `docs/launch-readiness/evidence/db-roles.log`
- `docs/launch-readiness/evidence/focused-go.log`
- `docs/launch-readiness/evidence/migrations-final.log`
- `docs/launch-readiness/evidence/migrations.log`
- `docs/launch-readiness/evidence/node-preview.log`
- `docs/launch-readiness/evidence/outage-check.log`
- `docs/launch-readiness/evidence/outage-preview.log`
- `docs/launch-readiness/evidence/owner-api-integration.log`
- `docs/launch-readiness/evidence/owner-baseline-migrations.log`
- `docs/launch-readiness/evidence/owner-fixed-migrations.log`
- `docs/launch-readiness/evidence/owner-lifecycle-after.log`
- `docs/launch-readiness/evidence/owner-lifecycle-before.log`
- `docs/launch-readiness/evidence/postgres-init.log`
- `docs/launch-readiness/evidence/pricing-source-outage.png`
- `docs/launch-readiness/evidence/public-playwright.log`
- `docs/launch-readiness/evidence/race.log`
- `docs/launch-readiness/evidence/release-api.log`
- `docs/launch-readiness/evidence/release-browser-check.log`
- `docs/launch-readiness/evidence/release-capabilities.json`
- `docs/launch-readiness/evidence/release-pricing.json`
- `docs/launch-readiness/evidence/settings-integration-final.log`
- `docs/launch-readiness/evidence/settings-integration.log`
- `docs/launch-readiness/evidence/web-build-final.log`
- `docs/launch-readiness/evidence/web-build.log`
- `docs/launch-readiness/evidence/web-check-final.log`
- `docs/launch-readiness/evidence/web-check.log`
- `docs/launch-readiness/route-state-inventory.csv`
- `docs/launch-readiness/settings-inventory.csv`
- `docs/launch-readiness/source-manifest.json`
- `docs/operations/PRODUCTION-DEPLOYMENT-GUIDE.md`
- `docs/operations/admin-surface-enablement.md`
- `docs/operations/observability.md`
- `docs/operations/persistence-migration.md`
- `docs/operations/production-cutover-runbook.md`
- `docs/operations/provider-adapter.md`
- `docs/operations/provider-certification-plan.md`
- `docs/operations/readme-conformance.md`
- `docs/operations/readme-gap-audit.md`
- `docs/operations/rls-phase2-completion.md`
- `docs/operations/unregistered-traders.md`
- `docs/payments/native-collectors.md`
- `docs/platform-improvements/CONSUMER-SALES.md`
- `docs/platform-improvements/DSA-REFERRALS.md`
- `docs/platform-improvements/ESSENTIAL-CHECKS.md`
- `docs/platform-improvements/IMPLEMENTATION.md`
- `docs/platform-improvements/PROVIDER-CONTRACTS.md`
- `docs/product/analytics-event-catalog.md`
- `docs/product/interface-copy.md`
- `docs/product/kredit-interface-standard.md`
- `docs/product/open-questions.md`
- `docs/product/pilot-kill-thresholds.md`
- `docs/product/pilot-scorecard.md`
- `docs/product/public-launch-and-admin-controls.md`
- `docs/product/readme-completion-plan.md`
- `docs/product/readme-completion-traceability.md`
- `docs/product/strategic-recommendations.md`
- `docs/product/usability-validation-guide.md`
- `docs/product/wave0-contracts.md`
- `docs/product/workstream-evidence.tsv`
- `docs/product/world-class-product-standard.md`
- `docs/quality/2026-09-19-improvements.md`
- `docs/quality/2026-09-19-isolation-closure.md`
- `docs/quality/2026-09-19-security-review/coverage.json`
- `docs/quality/2026-09-19-security-review/findings.json`
- `docs/quality/2026-09-19-security-review/report.md`
- `docs/quality/2026-09-19-security-review/scan-manifest.json`
- `docs/quality/2026-09-19-verification.md`
- `docs/quality/financial-flow-review.md`
- `docs/redesign/README.md`
- `docs/redesign/current-pages.md`
- `docs/redesign/current-user-flow.md`
- `docs/redesign/deployment-handoff.md`
- `docs/redesign/feature-map.md`
- `docs/redesign/implementation-status.md`
- `docs/release/audit-recovery-rollout.md`
- `docs/release/certification-report.md`
- `docs/release/go-live-runbook.md`
- `docs/release/readiness-checklist.md`
- `docs/release/wave5-accessibility-evidence.md`
- `docs/release/wave6-analytics-evidence.md`
- `docs/runbooks/README.md`
- `docs/runbooks/admin-workflows.md`
- `docs/runbooks/backup-restore.md`
- `docs/runbooks/break-glass-access.md`
- `docs/runbooks/business-settings.md`
- `docs/runbooks/dispute-adjustment.md`
- `docs/runbooks/failed-jobs.md`
- `docs/runbooks/failed-webhooks.md`
- `docs/runbooks/financial-operations.md`
- `docs/runbooks/mandate-cancellation.md`
- `docs/runbooks/mono-sweep.md`
- `docs/runbooks/operations-controls.md`
- `docs/runbooks/payment-reversal.md`
- `docs/runbooks/phase5-production-assurance.md`
- `docs/runbooks/pilot-scorecard.md`
- `docs/runbooks/production-pilot.md`
- `docs/runbooks/provider-reconciliation.md`
- `docs/runbooks/provider-simulator.md`
- `docs/runbooks/recovery-operations.md`
- `docs/runbooks/worker-operations.md`
- `docs/security/production-security-checklist.md`
- `docs/testing/admin-settings-2026-09-03.md`
- `docs/testing/admin-workflows-2026-09-03.md`
- `docs/testing/audit-2026-09-06-implementation.md`
- `docs/testing/audit-2026-09-06-refinement.md`
- `docs/testing/audit-2026-09-06-verification.md`
- `docs/testing/audit-2026-09-07-completion.md`
- `docs/testing/code-audit-2026-09-03-files.csv`
- `docs/testing/code-audit-2026-09-03.md`
- `docs/testing/code-audit-2026-09-04-files.csv`
- `docs/testing/code-audit-2026-09-04.md`
- `docs/testing/code-audit-fixes-2026-09-04.md`
- `docs/testing/code-completion-2026-09-02.md`
- `docs/testing/code-review-2026-09-02-files.tsv`
- `docs/testing/code-review-2026-09-02.md`
- `docs/testing/mono-sweep-evidence.md`
- `docs/testing/phase4-provider-evidence.template.json`
- `docs/testing/phase4-provider-verification.md`
- `docs/testing/phase6-hardening.md`
- `docs/testing/prelaunch-followup-2026-09-04.md`
- `docs/testing/solo-audit-2026-09-04-files.csv`
- `docs/testing/solo-audit-2026-09-04.md`
- `docs/testing/test-matrix.md`
- `docs/threat-model.md`
