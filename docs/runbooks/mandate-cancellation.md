# Mandate cancellation

Owner: payments operations. Confirm the authenticated buyer request or signed
provider event, the mandate ID, and any active collection reservation.

Cancel through the mandate service, append the mandate event, and suspend
future collection before notifying the supplier. Existing obligations remain
open and require an alternative payment path. If cancellation is erroneous,
only a fresh provider authorization may reactivate the mandate; never edit the
event history.

If a cancellation or restoration is saved only partly, `app.mandate_changes`
keeps it open and background work retries it every ten minutes. A restored
permission takes no payment while its row is open. A cancellation still open
after seven days is no longer retried: the permission stays paused, and the
bank or provider must be asked to end it.
