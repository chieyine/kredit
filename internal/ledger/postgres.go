package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"kredit/internal/outbox"
	"kredit/internal/platform/txcleanup"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore is the durable journal implementation. A single database
// transaction writes the journal header and every posting, and the unique
// idempotency key makes retries return the original transaction.
type PostgresStore struct {
	pool   *pgxpool.Pool
	outbox *outbox.Store
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

func NewPostgresStoreWithOutbox(pool *pgxpool.Pool, events *outbox.Store) *PostgresStore {
	return &PostgresStore{pool: pool, outbox: events}
}

func (s *PostgresStore) PostPayment(paymentID string, amount Money, source string, effectiveAt time.Time, key string) (Transaction, error) {
	settlement, err := settlementAccount(source)
	if err != nil {
		return Transaction{}, err
	}
	return s.post(Transaction{EventType: "payment_recognized", ReferenceType: "payment", ReferenceID: paymentID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: settlement, Debit: amount}, {Account: AccountTradeReceivable, Credit: amount}}})
}

func (s *PostgresStore) PostPaymentReversal(paymentID string, amount Money, source string, effectiveAt time.Time, key string) (Transaction, error) {
	settlement, err := settlementAccount(source)
	if err != nil {
		return Transaction{}, err
	}
	return s.post(Transaction{EventType: "payment_reversed", ReferenceType: "payment", ReferenceID: paymentID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: AccountTradeReceivable, Debit: amount}, {Account: settlement, Credit: amount}}})
}

func (s *PostgresStore) PostCollectionFee(paymentID string, amount Money, effectiveAt time.Time, key string) (Transaction, error) {
	return s.post(Transaction{EventType: "collection_fee_accrued", ReferenceType: "payment", ReferenceID: paymentID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: AccountSupplierFeeReceivable, Debit: amount}, {Account: AccountPlatformCollectionRevenue, Credit: amount}}})
}

func (s *PostgresStore) PostCollectionFeeReversal(paymentID string, amount Money, effectiveAt time.Time, key string) (Transaction, error) {
	return s.post(Transaction{EventType: "collection_fee_reversed", ReferenceType: "payment", ReferenceID: paymentID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: AccountPlatformCollectionRevenue, Debit: amount}, {Account: AccountSupplierFeeReceivable, Credit: amount}}})
}

// PostPaymentEntryTx writes a payment or collection-fee journal and its outbox
// event inside the caller's transaction.
func (s *PostgresStore) PostPaymentEntryTx(ctx context.Context, tx pgx.Tx, eventType, paymentID, debitAccount, creditAccount string, amount Money, effectiveAt time.Time, key string) (Transaction, error) {
	return s.postTx(ctx, tx, Transaction{EventType: eventType, ReferenceType: "payment", ReferenceID: paymentID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: debitAccount, Debit: amount}, {Account: creditAccount, Credit: amount}}})
}

func (s *PostgresStore) PostAdjustment(referenceID string, amount Money, adjustmentType string, effectiveAt time.Time, key string) (Transaction, error) {
	account := AccountReturnsAdjustment
	refType := "dispute"
	if adjustmentType == "write_off" {
		// A write-off references the obligation it forgives, not a dispute.
		// payments.RebuildContext only counts a write_off as forgiven principal
		// when its reference_type is "obligation"; anything else is invisible to
		// the balance rebuild and the debt comes back.
		account = AccountWriteOff
		refType = "obligation"
	} else if adjustmentType == "credit_note" {
		refType = "credit_note"
	} else if adjustmentType != "dispute_adjustment" {
		return Transaction{}, errors.New("invalid adjustment type")
	}
	return s.post(Transaction{EventType: adjustmentType, ReferenceType: refType, ReferenceID: referenceID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: account, Debit: amount}, {Account: AccountTradeReceivable, Credit: amount}}})
}

func (s *PostgresStore) PostFeeWaiver(referenceID string, amount Money, effectiveAt time.Time, key string) (Transaction, error) {
	return s.post(Transaction{EventType: "fee_waived", ReferenceType: "obligation", ReferenceID: referenceID, IdempotencyKey: key, EffectiveAt: effectiveAt, Postings: []Posting{{Account: AccountPlatformServiceRevenue, Debit: amount}, {Account: AccountSupplierFeeReceivable, Credit: amount}}})
}

func (s *PostgresStore) PostActivation(obligationID string, principal Money, effectiveAt time.Time, key string) (Transaction, error) {
	baseFee, err := BaseFee(principal)
	if err != nil {
		return Transaction{}, err
	}
	return s.PostActivationWithFee(obligationID, principal, baseFee, effectiveAt, key)
}

// PostActivationTx writes activation postings and their outbox event inside a
// caller-owned transaction so a larger financial aggregate can commit once.
func (s *PostgresStore) PostActivationTx(ctx context.Context, tx pgx.Tx, obligationID string, principal Money, effectiveAt time.Time, key string) (Transaction, error) {
	baseFee, err := BaseFee(principal)
	if err != nil {
		return Transaction{}, err
	}
	return s.PostActivationWithFeeTx(ctx, tx, obligationID, principal, baseFee, effectiveAt, key)
}

func settlementAccount(source string) (string, error) {
	switch source {
	case "integrated_voluntary", "supplier_recorded_transfer", "buyer_payment_claim", "cash_recorded", "adjustment":
		return AccountVoluntarySettlement, nil
	case "kredit_collection":
		return AccountCollectionSettlement, nil
	default:
		return "", errors.New("invalid payment source")
	}
}

func (s *PostgresStore) post(transaction Transaction) (posted Transaction, retErr error) {
	if s == nil || s.pool == nil {
		return Transaction{}, errors.New("ledger database is not configured")
	}
	if err := validateTransaction(transaction); err != nil {
		return Transaction{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Transaction{}, err
	}
	defer txcleanup.Finish(ctx, tx, &retErr)
	result, err := s.postTx(ctx, tx, transaction)
	if err != nil {
		return Transaction{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Transaction{}, err
	}
	return result, nil
}

func (s *PostgresStore) postTx(ctx context.Context, tx pgx.Tx, transaction Transaction) (Transaction, error) {
	if tx == nil {
		return Transaction{}, errors.New("ledger transaction is required")
	}
	if err := validateTransaction(transaction); err != nil {
		return Transaction{}, err
	}
	// Preserve whether the caller omitted the date before assigning a default.
	// Otherwise a zero-date retry would compare a new clock reading with the
	// original journal's effective date and incorrectly conflict.
	requested := transaction
	if transaction.EffectiveAt.IsZero() {
		transaction.EffectiveAt = time.Now().UTC()
	}
	transaction.EffectiveAt = transaction.EffectiveAt.UTC().Truncate(time.Microsecond)
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO ledger.transactions (event_type, reference_type, reference_id, idempotency_key, effective_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id::text`, transaction.EventType, transaction.ReferenceType, transaction.ReferenceID, transaction.IdempotencyKey, transaction.EffectiveAt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = tx.QueryRow(ctx, `SELECT id::text FROM ledger.transactions WHERE idempotency_key = $1`, transaction.IdempotencyKey).Scan(&id); err != nil {
			return Transaction{}, err
		}
		result, err := loadTransaction(ctx, tx, id)
		if err != nil {
			return Transaction{}, err
		}
		if !sameTransactionIntent(result, requested) {
			return Transaction{}, errors.New("idempotency key was reused for a different ledger transaction")
		}
		if err := s.appendOutbox(ctx, tx, result); err != nil {
			return Transaction{}, err
		}
		return result, nil
	}
	if err != nil {
		return Transaction{}, err
	}
	for _, posting := range transaction.Postings {
		var inserted int64
		err = tx.QueryRow(ctx, `
			INSERT INTO ledger.postings (transaction_id, account_id, debit_kobo, credit_kobo)
			SELECT $1::uuid, id, $3, $4 FROM ledger.accounts WHERE code = $2
			RETURNING 1`, id, posting.Account, int64(posting.Debit), int64(posting.Credit)).Scan(&inserted)
		if err != nil {
			return Transaction{}, fmt.Errorf("insert ledger posting %s: %w", posting.Account, err)
		}
	}
	result, err := loadTransaction(ctx, tx, id)
	if err != nil {
		return Transaction{}, err
	}
	if err := s.appendOutbox(ctx, tx, result); err != nil {
		return Transaction{}, err
	}
	return result, nil
}

func (s *PostgresStore) appendOutbox(ctx context.Context, tx pgx.Tx, transaction Transaction) error {
	if s.outbox == nil {
		return nil
	}
	payload, err := json.Marshal(transaction)
	if err != nil {
		return err
	}
	_, err = s.outbox.AppendTx(ctx, tx, outbox.Event{
		AggregateType:  transaction.ReferenceType,
		AggregateID:    transaction.ReferenceID,
		EventType:      "ledger." + transaction.EventType,
		Payload:        payload,
		IdempotencyKey: "ledger:" + transaction.IdempotencyKey,
	})
	return err
}

func loadTransaction(ctx context.Context, tx pgx.Tx, id string) (Transaction, error) {
	var result Transaction
	if err := tx.QueryRow(ctx, `SELECT id::text, event_type, reference_type, reference_id, idempotency_key, effective_at, recorded_at FROM ledger.transactions WHERE id = $1::uuid`, id).Scan(&result.ID, &result.EventType, &result.ReferenceType, &result.ReferenceID, &result.IdempotencyKey, &result.EffectiveAt, &result.RecordedAt); err != nil {
		return Transaction{}, err
	}
	rows, err := tx.Query(ctx, `SELECT accounts.code, postings.debit_kobo, postings.credit_kobo FROM ledger.postings postings JOIN ledger.accounts accounts ON accounts.id = postings.account_id WHERE postings.transaction_id = $1::uuid ORDER BY postings.id`, id)
	if err != nil {
		return Transaction{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var posting Posting
		if err := rows.Scan(&posting.Account, &posting.Debit, &posting.Credit); err != nil {
			return Transaction{}, err
		}
		result.Postings = append(result.Postings, posting)
	}
	if err := rows.Err(); err != nil {
		return Transaction{}, err
	}
	return result, nil
}

// GetByReferenceContext returns the journal one business holds for one record.
// The business and the kind of record are both required: identifiers alone do
// not say whose books, or which books, an entry belongs to.
func (s *PostgresStore) GetByReferenceContext(ctx context.Context, organizationID, referenceType, referenceID string) ([]Transaction, error) {
	return s.GetByReferencesContext(ctx, organizationID, referenceType, []string{referenceID})
}

// GetByReferencesContext is GetByReferenceContext for several records at once.
func (s *PostgresStore) GetByReferencesContext(ctx context.Context, organizationID, referenceType string, referenceIDs []string) (_ []Transaction, retErr error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("ledger database is not configured")
	}
	if organizationID == "" || referenceType == "" || slices.Contains(referenceIDs, "") {
		return nil, errJournalScope
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer txcleanup.Finish(ctx, tx, &retErr)
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_user_id','',true),set_config('app.current_organization_id',$1,true)`, organizationID); err != nil {
		return nil, err
	}
	txRows, err := tx.Query(ctx, `
		SELECT id::text, event_type, reference_type, reference_id, idempotency_key, effective_at, recorded_at
		FROM ledger.transactions
		WHERE organization_id = $1::uuid AND reference_type = $2 AND reference_id = ANY($3)
		ORDER BY effective_at, recorded_at, id`, organizationID, referenceType, referenceIDs)
	if err != nil {
		return nil, err
	}
	defer txRows.Close()

	transactions := make([]Transaction, 0)
	txMap := make(map[string]*Transaction)
	ids := make([]string, 0)

	for txRows.Next() {
		var t Transaction
		if err := txRows.Scan(&t.ID, &t.EventType, &t.ReferenceType, &t.ReferenceID, &t.IdempotencyKey, &t.EffectiveAt, &t.RecordedAt); err != nil {
			return nil, err
		}
		t.Postings = make([]Posting, 0)
		transactions = append(transactions, t)
		ids = append(ids, t.ID)
	}
	if err := txRows.Err(); err != nil {
		return nil, err
	}
	txRows.Close()

	if len(ids) == 0 {
		return transactions, nil
	}

	for i := range transactions {
		txMap[transactions[i].ID] = &transactions[i]
	}

	pRows, err := tx.Query(ctx, `
		SELECT postings.transaction_id::text, accounts.code, postings.debit_kobo, postings.credit_kobo
		FROM ledger.postings postings
		JOIN ledger.accounts accounts ON accounts.id = postings.account_id
		WHERE postings.transaction_id = ANY($1::uuid[])
		ORDER BY postings.id`, ids)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()

	for pRows.Next() {
		var txID string
		var p Posting
		if err := pRows.Scan(&txID, &p.Account, &p.Debit, &p.Credit); err != nil {
			return nil, err
		}
		if t, ok := txMap[txID]; ok {
			t.Postings = append(t.Postings, p)
		}
	}
	if err := pRows.Err(); err != nil {
		return nil, err
	}

	return transactions, nil
}

func (s *PostgresStore) PostActivationWithFeeTx(ctx context.Context, tx pgx.Tx, id string, principal, fee Money, at time.Time, key string) (Transaction, error) {
	t, err := activationTransaction(id, principal, fee, at, key)
	if err != nil {
		return t, err
	}
	return s.postTx(ctx, tx, t)
}

// PostAdjustmentTx writes an adjustment journal inside a caller-owned
// transaction so the forgiveness and the balance it forgives commit together.
// PostAdjustment opens its own transaction and must not be used from a domain
// transaction that can still roll back.
func (s *PostgresStore) PostAdjustmentTx(ctx context.Context, tx pgx.Tx, referenceID string, amount Money, adjustmentType string, at time.Time, key string) (Transaction, error) {
	account := AccountReturnsAdjustment
	refType := "dispute"
	switch adjustmentType {
	case "write_off":
		account = AccountWriteOff
		refType = "obligation"
	case "credit_note":
		refType = "credit_note"
	case "dispute_adjustment":
	default:
		return Transaction{}, errors.New("invalid adjustment type")
	}
	return s.postTx(ctx, tx, Transaction{EventType: adjustmentType, ReferenceType: refType, ReferenceID: referenceID, IdempotencyKey: key, EffectiveAt: at, Postings: []Posting{{Account: account, Debit: amount}, {Account: AccountTradeReceivable, Credit: amount}}})
}

// PostFeeReceiptTx closes supplier fee receivables without changing buyer debt.
func (s *PostgresStore) PostFeeReceiptTx(ctx context.Context, tx pgx.Tx, id string, amount Money, at time.Time) (Transaction, error) {
	return s.postTx(ctx, tx, Transaction{EventType: "platform_fee_received", ReferenceType: "fee_receipt", ReferenceID: id, IdempotencyKey: "fee-receipt:" + id, EffectiveAt: at, Postings: []Posting{{Account: AccountPlatformFeeCash, Debit: amount}, {Account: AccountSupplierFeeReceivable, Credit: amount}}})
}

func (s *PostgresStore) PostFeeRefundTx(ctx context.Context, tx pgx.Tx, id string, amount Money, at time.Time) (Transaction, error) {
	return s.postTx(ctx, tx, Transaction{EventType: "platform_fee_refunded", ReferenceType: "fee_receipt", ReferenceID: id, IdempotencyKey: "fee-refund:" + id, EffectiveAt: at, Postings: []Posting{{Account: AccountSupplierFeeReceivable, Debit: amount}, {Account: AccountPlatformFeeCash, Credit: amount}}})
}

func (s *PostgresStore) PostSellerSettlementTx(ctx context.Context, tx pgx.Tx, id string, amount Money, direction string, at time.Time) (Transaction, error) {
	if amount <= 0 || (direction != "paid" && direction != "returned") {
		return Transaction{}, errors.New("valid seller settlement evidence is required")
	}
	postings := []Posting{{Account: AccountSellerBankSettlement, Debit: amount}, {Account: AccountCollectionSettlement, Credit: amount}}
	if direction == "returned" {
		postings = []Posting{{Account: AccountCollectionSettlement, Debit: amount}, {Account: AccountSellerBankSettlement, Credit: amount}}
	}
	return s.postTx(ctx, tx, Transaction{EventType: "seller_settlement_" + direction, ReferenceType: "seller_settlement_receipt", ReferenceID: id, IdempotencyKey: "seller-settlement:" + id, EffectiveAt: at, Postings: postings})
}

// A fee retained from the seller's proceeds reduces the seller's principal
// control and fee receivable. Its bank settlement is still outstanding.
func (s *PostgresStore) PostSplitFeeTx(ctx context.Context, tx pgx.Tx, id string, amount Money, reversed bool, at time.Time) (Transaction, error) {
	postings := []Posting{{Account: AccountPrincipalOriginated, Debit: amount}, {Account: AccountSupplierFeeReceivable, Credit: amount}, {Account: AccountPlatformFeeClearing, Debit: amount}, {Account: AccountCollectionSettlement, Credit: amount}}
	event := "split_fee_allocated"
	if reversed {
		event = "split_fee_reversed"
		for i := range postings {
			postings[i].Debit, postings[i].Credit = postings[i].Credit, postings[i].Debit
		}
	}
	return s.postTx(ctx, tx, Transaction{EventType: event, ReferenceType: "payment", ReferenceID: id, IdempotencyKey: event + ":" + id, EffectiveAt: at, Postings: postings})
}

func (s *PostgresStore) PostFeeProviderDebitTx(ctx context.Context, tx pgx.Tx, id string, amount Money, at time.Time) (Transaction, error) {
	return s.postTx(ctx, tx, Transaction{EventType: "fee_debit_received", ReferenceType: "fee_debit", ReferenceID: id, IdempotencyKey: "fee-debit:" + id, EffectiveAt: at, Postings: []Posting{{Account: AccountPlatformFeeClearing, Debit: amount}, {Account: AccountSupplierFeeReceivable, Credit: amount}}})
}

func (s *PostgresStore) PostFeeBankTx(ctx context.Context, tx pgx.Tx, id string, amount Money, returned bool, at time.Time) (Transaction, error) {
	postings := []Posting{{Account: AccountPlatformFeeCash, Debit: amount}, {Account: AccountPlatformFeeClearing, Credit: amount}}
	if returned {
		for i := range postings {
			postings[i].Debit, postings[i].Credit = postings[i].Credit, postings[i].Debit
		}
	}
	return s.postTx(ctx, tx, Transaction{EventType: "fee_bank_recorded", ReferenceType: "fee_bank_receipt", ReferenceID: id, IdempotencyKey: "fee-bank:" + id, EffectiveAt: at, Postings: postings})
}
func (s *PostgresStore) PostFeeDebitReversalTx(ctx context.Context, tx pgx.Tx, id string, amount Money, at time.Time) (Transaction, error) {
	return s.postTx(ctx, tx, Transaction{EventType: "fee_debit_reversed", ReferenceType: "fee_debit", ReferenceID: id, IdempotencyKey: "fee-debit-reversed:" + id, EffectiveAt: at, Postings: []Posting{{Account: AccountSupplierFeeReceivable, Debit: amount}, {Account: AccountPlatformFeeClearing, Credit: amount}}})
}
