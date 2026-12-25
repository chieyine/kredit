# Payment reversal

Owner: finance operations. Verify the original payment, reversal reason,
provider evidence, and that the request is authorized and idempotent.

A bank collection can be removed only after its provider reports the reversal.
Check the collection with the provider first; Kredit records the returned state
on the attempt. The application and the database both refuse the reversal until
then, and the sale page does not offer bank collections for removal.

Create an immutable reversal event and balanced compensating ledger postings.
Rebuild affected cached balances and schedule allocations, then reconcile the
obligation. Do not delete or overwrite the original payment. Escalate
duplicate or over-limit reversals to finance leadership.
