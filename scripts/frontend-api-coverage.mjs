#!/usr/bin/env node
// This is a route-to-screen inventory, not executable or method-level coverage.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import {
  root,
  listing,
  routes,
  frontendSource as frontend,
  normalize as normalise,
  knownOperations,
} from "./api-operation-inventory.mjs";

const expandedFrontend = frontend
  .replace(/\$\{[^}]*['"]\?[^}]*\}|\$\{[^}]*(?:query|Query)[^}]*\}/g, "")
  .replace(/\$\{[^}]+\}/g, "{id}");
const directPaths = new Set(
  [...expandedFrontend.matchAll(/\/api\/v1\/[A-Za-z0-9_./?&={}:~-]*/g)].map(
    (match) => normalise(match[0]),
  ),
);
for (const match of frontend.matchAll(
  /api\.(?:GET|POST|PUT|PATCH|DELETE)\(\s*['"]([^'"]+)/g,
))
  directPaths.add(normalise(`/api/v1${match[1]}`));

// These routes are deliberately not separate product screens. The reason is
// kept beside the exception so a new backend route cannot silently disappear.
const noSeparateScreen = new Map([
  [
    "GET /api/v1/organizations/{id}/distributor-imports",
    "Contact-import API; bulk import is outside the launch interface.",
  ],
  [
    "POST /api/v1/organizations/{id}/distributor-imports",
    "Contact-import API; bulk import is outside the launch interface.",
  ],
  [
    "POST /api/v1/organizations/{id}/distributor-imports/{id}/rows/{id}",
    "Contact-import API; bulk import is outside the launch interface.",
  ],
  [
    "GET /api/v1/buyer/disputes",
    "Dispute list API; purchases link to each dispute directly.",
  ],
  [
    "POST /api/v1/organizations/{id}/dsa",
    "Referral attribution API; there is no business referral dashboard.",
  ],
  [
    "POST /api/v1/organizations/{id}/reports/exports",
    "Financial CSV export API; there is no separate reporting screen.",
  ],
  [
    "POST /api/v1/organizations/{id}/corrections/{id}/decide",
    "Financial correction review API; there is no separate business activity screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/distributor-imports/{id}",
    "Contact-import API; bulk import is outside the launch interface.",
  ],
  [
    "POST /api/v1/organizations/{id}/distributor-imports/{id}",
    "Contact-import API; bulk import is outside the launch interface.",
  ],
  [
    "GET /api/v1/organizations/{id}/distributor-invitations",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/audit-events",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/operations",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/provider-status",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/readiness",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/reports/ageing",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/reports/fees",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "GET /api/v1/organizations/{id}/corrections",
    "Business reporting and diagnostics API; no separate launch screen.",
  ],
  [
    "POST /api/v1/organizations/{id}/trade-lines",
    "Capability-gated API for credit-limit creation; the simple interface displays limits.",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/line-items",
    "API-only item setup; deliveries screen reads but does not create line items",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/shipments/{id}/receipt",
    "API-only item-level buyer receipt; existing buyer UI confirms aggregate receipt only",
  ],

  [
    "POST /api/v1/organizations/{id}/erp/reconcile",
    "API-only comparison report; browser controller and broader accounting verification remain pending",
  ],
  [
    "POST /api/v1/webhooks/paystack/{id}",
    "provider-to-server callback; no browser action",
  ],
  [
    "POST /api/v1/webhooks/bank/{id}",
    "provider-to-server callback; no browser action",
  ],
  ["GET /healthz", "service health check"],
  ["GET /readyz", "service readiness check"],
  ["POST /api/v1/webhooks/collection/{id}", "provider-to-server webhook"],
  ["POST /api/v1/webhooks/messaging/whatsapp", "provider-to-server webhook"],
  ["GET /api/v1/ops/metrics/prometheus", "machine-readable monitoring feed"],
  [
    "POST /api/v1/organizations/{id}/documents/upload-slot",
    "used behind the document uploader",
  ],
  [
    "POST /api/v1/organizations/{id}/documents/{id}/complete",
    "used behind the document uploader",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/reconciliation",
    "internal repair and diagnostic action",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/reconciliation/rebuild",
    "internal repair and diagnostic action",
  ],
  [
    "GET /api/v1/buyer/credit-requests/{id}/agreement",
    "included in the full buyer sale response",
  ],
  [
    "GET /api/v1/buyer/credit-requests/{id}/payments",
    "included on the buyer obligation screen",
  ],
  [
    "GET /api/v1/buyer/credit-requests/{id}/schedule",
    "included on the buyer obligation screen",
  ],
  ["POST /webhooks/mono", "provider-to-server webhook"],
  ["POST /api/v1/webhooks/mono", "provider-to-server webhook"],
  ["POST /api/v1/webhooks/notifications/{id}", "provider-to-server webhook"],
  [
    "POST /api/v1/buyer/businesses/{id}/repayment-customer",
    "provider customer setup behind authorization session",
  ],
  [
    "GET /api/v1/organizations/{id}",
    "the organisation list already returns each full business record",
  ],
]);

// Some screens build endpoint paths from a shared base or action name. Static
// string matching cannot reconstruct those paths, so each one is tied to the
// component that exposes it. Removing that component makes this check fail.
const coveredThroughComponent = new Map([
  [
    "GET /api/v1/me/privacy-requests",
    "web/src/routes/account/privacy/+page.svelte",
  ],
  [
    "GET /api/v1/identity/checks/{id}/{id}/document",
    "web/src/lib/components/IdentityChecks.svelte",
  ],
  [
    "POST /api/v1/identity/checks/{id}/{id}/document",
    "web/src/lib/components/IdentityChecks.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-notes/{id}/approve",
    "web/src/routes/workspace/sales/[id]/deliveries/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/trade-lines",
    "web/src/routes/workspace/sales/limits/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/deliveries",
    "web/src/routes/workspace/sales/[id]/deliveries/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/shipments",
    "web/src/routes/workspace/sales/[id]/deliveries/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/credit-notes",
    "web/src/routes/workspace/sales/[id]/deliveries/+page.svelte",
  ],

  [
    "POST /api/v1/buyer-invitations/{id}/otp",
    "web/src/routes/buyer-invitations/[token]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer-invitations/{id}/accept",
    "web/src/routes/buyer-invitations/[token]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/mandates/{id}/refresh",
    "web/src/routes/workspace/purchases/mandates/+page.svelte",
  ],
  ["GET /api/v1/dsa/code/{id}", "web/src/routes/join/+page.svelte"],
  [
    "GET /api/v1/organizations/{id}/payments",
    "web/src/routes/workspace/money/received/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/customers/{id}/history",
    "web/src/routes/workspace/partners/customers/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/customers/{id}/statement",
    "web/src/routes/workspace/partners/customers/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/mandate",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/accept",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/decline",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/receipt",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/payment-claims",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/payment-link",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/pay",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/credit-requests/{id}/disputes",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/payment-claims",
    "web/src/routes/workspace/money/received/+page.svelte",
  ],
  [
    "POST /api/v1/ops/privacy-requests/{id}/decide",
    "web/src/routes/admin/privacy/+page.svelte",
  ],
  [
    "POST /api/v1/ops/privacy-requests/{id}/complete",
    "web/src/routes/admin/privacy/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/onboarding/contacts/challenges",
    "web/src/routes/workspace/onboarding/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/onboarding/contacts/verify",
    "web/src/routes/workspace/onboarding/+page.svelte",
  ],
  [
    "PATCH /api/v1/organizations/{id}/onboarding/representative",
    "web/src/routes/workspace/onboarding/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/onboarding/kyb",
    "web/src/routes/workspace/onboarding/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/onboarding/kyb/reconcile",
    "web/src/routes/workspace/onboarding/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/onboarding/consents",
    "web/src/routes/workspace/onboarding/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/mandates/{id}/cancel",
    "web/src/routes/workspace/purchases/mandates/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/mandates/{id}/restore",
    "web/src/routes/workspace/purchases/mandates/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/disputes/{id}/evidence",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/collections",
    "web/src/routes/workspace/money/collections/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/overdue",
    "web/src/routes/workspace/today/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/send",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/cancel",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/release",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/payments",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/payments",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/payment-claims",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/schedule",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/schedule",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/collection/eligibility",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/credit-requests/{id}/collections",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/collections/{id}/retry",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/collections/{id}/reconcile",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/disputes",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/disputes",
    "web/src/routes/workspace/today/+page.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/disputes/{id}/evidence",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/disputes/{id}/decide",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/credit-requests/{id}/write-off",
    "web/src/routes/workspace/sales/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/reports/receivables",
    "web/src/routes/workspace/today/+page.svelte",
  ],
  ["GET /api/v1/ops/metrics", "web/src/routes/admin/diagnostics/+page.svelte"],
  [
    "POST /api/v1/buyer/disputes/{id}/documents",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "GET /api/v1/buyer/disputes/{id}/documents/{id}",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "GET /api/v1/buyer/disputes/{id}/documents/{id}/download",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "POST /api/v1/organizations/{id}/disputes/{id}/documents",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/disputes/{id}/documents/{id}",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/disputes/{id}/documents/{id}/download",
    "web/src/lib/components/DisputeDetail.svelte",
  ],
  [
    "GET /api/v1/ops/disputes/{id}/documents/{id}",
    "web/src/routes/admin/disputes/[id]/+page.svelte",
  ],
  [
    "GET /api/v1/buyer/credit-requests/{id}/invoice",
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/relationships/consents",
    "web/src/routes/account/suppliers/+page.svelte",
  ],
  [
    "POST /api/v1/buyer/bank-authorization/{id}",
    "web/src/routes/workspace/purchases/bank-authorization/[reference]/+page.svelte",
  ],
  [
    "POST /api/v1/ops/business-policies",
    "web/src/routes/admin/settings/+page.svelte",
  ],
  [
    "GET /api/v1/organizations/{id}/due",
    "web/src/routes/workspace/today/+page.svelte",
  ],
]);

for (const [route, file] of coveredThroughComponent) {
  if (!listing.stdout.split("\n").includes(file))
    throw new Error(`${route} points to missing frontend component ${file}`);
}

// These paths are assembled from local helper/base variables. Check their
// actual request expressions as well as the screen mapping above.
const dynamicBindings = [
  [
    "web/src/routes/account/privacy/+page.svelte",
    ["`/api/v1/me/privacy-requests${pageQuery(before)}`"],
  ],
  [
    "web/src/routes/workspace/sales/limits/+page.svelte",
    ["checkedJSON(`${base}/trade-lines`"],
  ],
  [
    "web/src/routes/workspace/sales/[id]/deliveries/+page.svelte",
    [
      "checkedJSON(`${base}/deliveries`",
      "`${base}/shipments`",
      "`${base}/credit-notes`",
    ],
  ],
  [
    "web/src/routes/buyer-invitations/[token]/+page.svelte",
    [
      "checkedJSON(invitationPath()+'/otp'",
      "{method:'POST'}",
      "new MutationIntent('accept-buyer-invitation',invitationPath()+'/accept')",
      "acceptance.run(",
    ],
  ],
  [
    "web/src/routes/workspace/money/received/+page.svelte",
    ["checkedJSON(`${root}/payments`"],
  ],
  [
    "web/src/routes/workspace/partners/customers/[id]/+page.svelte",
    [
      "checkedJSON(`${base}/history${query}`",
      "checkedJSON(`${base}/statement${query}`",
    ],
  ],
];
for (const [file, bindings] of dynamicBindings) {
  const source = readFileSync(resolve(root, file), "utf8").replace(/\s+/g, "");
  for (const binding of bindings) {
    const target = binding.replace(/\s+/g, "");
    if (!source.includes(target))
      throw new Error(
        `Dynamic API controller is missing in ${file}: ${binding}`,
      );
  }
}

// Dynamic financial actions must retain their actual controller binding, not
// merely the page filename. Browser regression tests exercise the transitions.
const buyerController = readFileSync(
  resolve(
    root,
    "web/src/routes/workspace/purchases/orders/[requestID]/+page.svelte",
  ),
  "utf8",
).replace(/\s+/g, "");
for (const action of [
  "mandate",
  "accept",
  "decline",
  "receipt",
  "payment-claims",
  "payment-link",
  "disputes",
]) {
  if (!buyerController.includes(`perform('${action}'`))
    throw new Error(`Buyer ${action} controller is missing`);
}
const methodKnown = new Set(
  [...knownOperations].map((operation) => operation.split(" ")[1]),
);
const missing = routes.filter(({ method, path }) => {
  if (knownOperations.has(`${method} ${path}`)) return false;
  // A bare mention cannot say which method it uses. It counts only while no call
  // on that path is known; a resolved GET must not hide an unused POST.
  if (directPaths.has(path) && !methodKnown.has(path)) return false;
  const key = `${method} ${path}`;
  return !noSeparateScreen.has(key) && !coveredThroughComponent.has(key);
});

if (missing.length) {
  for (const route of missing)
    process.stderr.write(`${route.method} ${route.path}\n`);
  process.stderr.write(
    `Frontend route inventory failed: ${missing.length} route(s) have no screen or recorded server-only reason.\n`,
  );
  process.exit(1);
}
process.stdout.write(
  `Frontend route inventory passed for ${routes.length} backend routes (${noSeparateScreen.size} intentionally have no separate screen). Path mentions are mapping hints, not proof of execution.\n`,
);
