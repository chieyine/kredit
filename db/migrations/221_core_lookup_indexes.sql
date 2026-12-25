-- +goose NO TRANSACTION
-- +goose Up
-- Built without blocking writes. If a build is interrupted, drop the invalid
-- index it leaves behind before running this migration again.
CREATE INDEX CONCURRENTLY IF NOT EXISTS postings_transaction_idx ON ledger.postings(transaction_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS obligations_supplier_idx ON app.obligations(supplier_organization_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS credit_requests_supplier_idx ON app.credit_requests(supplier_organization_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS trade_lines_supplier_idx ON app.trade_lines(supplier_organization_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS payments_obligation_idx ON app.payments(obligation_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS payments_supplier_idx ON app.payments(supplier_organization_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS reservations_obligation_idx ON app.collection_reservations(obligation_id,state);
CREATE INDEX CONCURRENTLY IF NOT EXISTS attempts_obligation_idx ON app.collection_attempts(obligation_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS attempts_reservation_idx ON app.collection_attempts(reservation_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS drawdowns_line_idx ON app.drawdowns(trade_line_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS drawdown_reservations_line_idx ON app.drawdown_reservations(trade_line_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS notifications_recipient_idx ON app.notifications(recipient_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS documents_organization_idx ON app.documents(organization_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS app.documents_organization_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.notifications_recipient_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.drawdown_reservations_line_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.drawdowns_line_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.attempts_reservation_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.attempts_obligation_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.reservations_obligation_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.payments_supplier_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.payments_obligation_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.trade_lines_supplier_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.credit_requests_supplier_idx;
DROP INDEX CONCURRENTLY IF EXISTS app.obligations_supplier_idx;
DROP INDEX CONCURRENTLY IF EXISTS ledger.postings_transaction_idx;
