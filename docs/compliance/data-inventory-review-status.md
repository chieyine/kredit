# Field inventory: structural coverage and review status

The canonical inventory is rendered from the original `data-inventory.tsv` plus the explicit records in `data-inventory-additions.json`:

```sh
python3 scripts/data-inventory.py > /tmp/kredit-data-inventory.tsv
```

The original 1,424 records are preserved byte-for-byte. The manifest records the 212 missing fields observed in the retained synthetic PostgreSQL schema for workflow 35571022032. The nine `app.runtime_process_instances` fields from migration 204 were added the same way, for 221 fields pending review. Migration 213 dropped the staff, delegation, branch and internal-approval tables: 135 of those pending fields were removed from the manifest, and 19 original records are listed in `data-inventory-retired.tsv` with the migration that dropped them, leaving 87 fields pending review. Later changes added eight more, all listed in the manifest. Migrations 227 to 229 added three more (`ledger.transactions.organization_id`, `app.buyer_invitations.lookup_window_started_at` and `app.account_recovery_requests.delivery_state`), and migration 235 added `app.otp_challenges.client_hash`, for 99 fields pending review. Migration 238 added the nine `app.mandate_changes` fields, for 108. The original file is not edited; a retired entry must match an existing record and name a real migration. It does not copy field names dynamically from a live database. The checker compares the complete resolved key set with the actual schema and fails for missing fields, extra fields, duplicates, malformed rows or incomplete metadata. Ordering is presentation, not a reason to omit or duplicate a record.

## No compliance sign-off is implied

The additions deliberately use `restricted_pending_review`. Access roles, effective row policies, field encryption, retention periods, lawful bases, accountable owners, external processors and transfer locations require review. This inventory is not authorization to delete financial or identity evidence, and does not certify those controls as implemented. The original entries retain their previous review status; preserving them does not constitute a fresh approval.

Before release, assign the accountable owners, confirm each control against code and deployment, and record approved classifications and retention/hold rules. Moving a field to a completed register must remove its provisional counterpart in the same reviewed change; duplicates are rejected rather than silently overwritten.

The parser and its negative tests run before the real-schema comparison. Missing or newly added schema fields must be reviewed and explicitly recorded; never regenerate an apparently complete inventory by inventing control approvals.
