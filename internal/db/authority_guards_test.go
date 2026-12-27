package db

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func (f ownershipFixture) member(user, business string) {
	f.exec(`INSERT INTO app.memberships(organization_id,user_id,role,status) VALUES($1::uuid,$2::uuid,'owner','active')`, business, user)
}

func TestOnlyAnotherAdministratorChangesAccountAccess(t *testing.T) {
	f := newOwnershipFixture(t)
	person, admin, support, org := f.user(), f.staff("platform_admin"), f.staff("support_agent"), f.business()
	f.member(person, org)
	colleague := f.user()
	const suspend = `UPDATE app.users SET status='suspended',version=version+1 WHERE id=$1::uuid`
	f.sees(1, "kredit_app", admin, "", suspend, person)
	f.sees(0, "kredit_app", support, "", suspend, person)
	f.sees(0, "kredit_app", colleague, org, suspend, person)
	f.refused("another administrator", "kredit_app", person, "", suspend, person)
	f.refused("another administrator", "kredit_app", admin, "", suspend, admin)
	const rename = `UPDATE app.users SET display_name='Changed' WHERE id=$1::uuid`
	f.sees(1, "kredit_app", person, "", rename, person)
	f.refused("only the account holder", "kredit_app", admin, "", rename, person)
	// Members of a business still see each other and can lock only themselves.
	f.sees(1, "kredit_app", colleague, org, `SELECT 1 FROM app.users WHERE id=$1::uuid`, person)
	f.sees(1, "kredit_app", person, org, `SELECT 1 FROM app.users WHERE id=$1::uuid FOR SHARE`, person)
	f.sees(1, "kredit_app", admin, "", `UPDATE app.organizations SET status='suspended',version=version+1 WHERE id=$1::uuid`, org)
	f.sees(0, "kredit_app", support, "", `UPDATE app.organizations SET status='suspended' WHERE id=$1::uuid`, org)
}

func TestLosingAccessEndsEverySession(t *testing.T) {
	f := newOwnershipFixture(t)
	person, admin := f.user(), f.staff("platform_admin")
	session := uuid.NewString()
	f.exec(`INSERT INTO app.sessions(id,user_id,token_hash,authentication_level,expires_at) VALUES($1::uuid,$2::uuid,decode(md5($1::text),'hex'),'AAL1',now()+interval '1 day')`, session, person)
	f.exec(`UPDATE app.sessions SET last_seen_at=now()-interval '1 hour' WHERE id=$1::uuid`, session)
	const touch = `SELECT app.touch_session($1::uuid,now()+interval '10 years')`
	f.exec(`SELECT set_config('app.current_user_id',$1,true)`, admin)
	f.exec(touch, session)
	f.sees(0, "kredit", "", "", `SELECT 1 FROM app.sessions WHERE id=$1::uuid AND last_seen_at>=now()`, session)
	f.exec(`SELECT set_config('app.current_user_id',$1,true)`, person)
	f.exec(touch, session)
	f.sees(1, "kredit", "", "", `SELECT 1 FROM app.sessions WHERE id=$1::uuid AND last_seen_at BETWEEN now() AND now()+interval '2 minutes'`, session)
	f.exec(`UPDATE app.users SET status='suspended' WHERE id=$1::uuid`, person)
	f.sees(1, "kredit", "", "", `SELECT 1 FROM app.sessions WHERE id=$1::uuid AND revoked_at IS NOT NULL`, session)
}

func TestCorrectionNeedsAnotherReviewer(t *testing.T) {
	f := newOwnershipFixture(t)
	org, requester, reviewer := f.business(), f.staff("compliance_reviewer"), f.staff("compliance_reviewer")
	owner := f.user()
	f.member(owner, org)
	id := uuid.NewString()
	const open = `INSERT INTO app.correction_requests(id,organization_id,subject_type,subject_id,requested_by,reason,state) VALUES($1::uuid,$2::uuid,'obligation',$1::uuid,$3::uuid,'Wrong amount',$4)`
	f.sees(1, "kredit_app", requester, org, open, id, org, requester, "OPEN")
	f.refused("row-level security", "kredit_app", requester, org, open, id, org, requester, "APPROVED")
	f.refused("row-level security", "kredit_app", owner, org, open, id, org, requester, "OPEN")
	f.exec(open, id, org, requester, "OPEN")
	const approve = `UPDATE app.correction_requests SET state='APPROVED' WHERE id=$1::uuid`
	f.sees(1, "kredit_app", reviewer, org, approve, id)
	f.refused("row-level security", "kredit_app", requester, org, approve, id)
	f.sees(0, "kredit_app", owner, org, approve, id)
	f.refused("cannot be reworded", "kredit_app", reviewer, org, `UPDATE app.correction_requests SET reason='Other' WHERE id=$1::uuid`, id)
	const decide = `INSERT INTO app.correction_decisions(request_id,reviewer_id,outcome,reason) VALUES($1::uuid,$2::uuid,'APPROVED','Checked')`
	f.refused("row-level security", "kredit_app", reviewer, org, decide, id, reviewer)
	f.exec(approve, id)
	f.sees(1, "kredit_app", reviewer, org, decide, id, reviewer)
	f.refused("row-level security", "kredit_app", owner, org, decide, id, owner)
	f.refused("cannot be reopened", "kredit_app", reviewer, org, `UPDATE app.correction_requests SET state='OPEN' WHERE id=$1::uuid`, id)
	f.sees(1, "kredit_app", owner, org, `SELECT 1 FROM app.correction_requests WHERE id=$1::uuid`, id)
}

func TestVerificationHistoryIsAppendOnly(t *testing.T) {
	f := newOwnershipFixture(t)
	org := f.business()
	f.exec(`INSERT INTO app.supplier_onboarding_revisions(organization_id,profile_version,change_type,actor_reference,snapshot) VALUES($1::uuid,1,'test','fixture','{}')`, org)
	f.refused("permission denied", "kredit_app", "", org, `UPDATE app.supplier_onboarding_revisions SET change_type='x'`)
	f.refused("append-only", "kredit", "", org, `UPDATE app.supplier_onboarding_revisions SET change_type='x' WHERE organization_id=$1::uuid`, org)
	f.refused("permission denied", "kredit_app", "", "", `SELECT * FROM app.reconcile_supplier_onboarding(now())`)
	if _, err := f.as("kredit_worker", "", "", `SELECT * FROM app.reconcile_supplier_onboarding(now())`); err != nil {
		t.Fatal(err)
	}
}

func TestOperationalRecordsFollowTheirWork(t *testing.T) {
	f := newOwnershipFixture(t)
	admin, support, person, org := f.staff("platform_admin"), f.staff("support_agent"), f.user(), f.business()
	event := uuid.NewString()
	const receive = `INSERT INTO app.provider_webhook_inbox(provider,event_id,event_type,payload,signature_valid) VALUES('fixture',$1,'x','{}',true)`
	f.sees(1, "kredit_worker", "", "", receive, event)
	f.refused("row-level security", "kredit_app", admin, "", receive, event)
	f.exec(receive, event)
	const read = `SELECT 1 FROM app.provider_webhook_inbox WHERE event_id=$1`
	f.sees(1, "kredit_worker", "", "", read, event)
	f.sees(1, "kredit_app", support, "", read, event)
	f.sees(0, "kredit_app", person, org, read, event)
	f.sees(1, "kredit_app", admin, "", read+" FOR UPDATE", event)
	f.sees(0, "kredit_app", support, "", read+" FOR UPDATE", event)

	hold := `INSERT INTO app.risk_holds(target_type,target_id,scope,reason,expires_at,created_by) VALUES('buyer',$1::uuid,'collection','Authority fixture',now()+interval '1 day',$2::uuid)`
	f.sees(1, "kredit_app", admin, "", hold, person, admin)
	f.refused("row-level security", "kredit_app", person, "", hold, person, person)
	f.exec(hold, person, admin)
	f.sees(0, "kredit_app", person, "", `SELECT 1 FROM app.risk_holds WHERE target_id=$1::uuid`, person)
	// The hold still stops the sale or debit, whoever asks.
	for _, role := range []string{"kredit_app", "kredit_worker"} {
		f.sees(1, role, "", "", `SELECT 1 WHERE app.risk_hold_active('buyer',$1::uuid,'collection')`, person)
	}
	f.sees(0, "kredit_app", person, "", `SELECT 1 WHERE app.risk_hold_active('buyer',$1::uuid,'credit')`, person)

	const chat = `INSERT INTO app.messaging_events(provider,provider_event_id,sender,payload_hash,command_type) VALUES('whatsapp',$1,'x','x','UNKNOWN')`
	f.sees(1, "kredit_app", "", "", chat, event)
	f.refused("row-level security", "kredit_app", person, "", chat, event)
}

func TestMoneyRecordsMustBePossible(t *testing.T) {
	f := newOwnershipFixture(t)
	org := f.business()
	f.refused("settlement_events_split_check", "kredit", "", "", `INSERT INTO app.settlement_events(supplier_organization_id,provider,provider_settlement_reference,gross_amount_kobo,fee_amount_kobo,net_amount_kobo,state) VALUES($1::uuid,'fixture',$1::text,100,10,80,'settled')`, org)
	for _, metadata := range []string{`{}`, `{"amount_kobo":null}`, `{"amount_kobo":"100"}`, `{"amount_kobo":0}`, `{"amount_kobo":1.5}`} {
		f.refused("needs its amount in kobo", "kredit", "", "", `INSERT INTO app.operation_actions(actor_user_id,organization_id,action,resource_type,resource_id,reason,metadata) VALUES($1::uuid,$2::uuid,'write_off','obligation',$2::uuid,'Authority fixture',$3::jsonb)`, f.user(), org, metadata)
	}
}

func TestBankPermissionFollowsItsSteps(t *testing.T) {
	f := newOwnershipFixture(t)
	buyer, admin := f.user(), f.staff("platform_admin")
	ref := uuid.NewString()
	const create = `INSERT INTO app.bank_debit_enrollments(provider,reference,user_id,input,state) VALUES('fixture',$1,$2::uuid,'{}',$3)`
	f.sees(1, "kredit_app", buyer, "", create, ref, buyer, "DRAFT")
	f.refused("must start as a draft", "kredit_app", buyer, "", create, ref, buyer, "CONFIRMED")
	f.refused("permission denied", "kredit_worker", buyer, "", create, ref, buyer, "DRAFT")
	f.exec(create, ref, buyer, "STARTED")
	f.sees(1, "kredit_worker", buyer, "", `SELECT 1 FROM app.bank_debit_enrollments WHERE reference=$1`, ref)
	const review = `UPDATE app.bank_debit_enrollments SET state='DRAFT',result='{}',reviewed_by=$2::uuid,review_note='Provider confirmed nothing was created',version=version+1 WHERE reference=$1`
	f.sees(1, "kredit_app", buyer, "", review, ref, admin)
	f.refused("administrator must review", "kredit_app", buyer, "", review, ref, buyer)
	const confirm = `UPDATE app.bank_debit_enrollments SET state='CONFIRMED',result=$2::jsonb,version=version+1 WHERE reference=$1`
	f.sees(1, "kredit_app", buyer, "", confirm, ref, `{"reference":"bank-1"}`)
	f.refused("needs its bank reference", "kredit_app", buyer, "", confirm, ref, `{}`)
	f.exec(confirm, ref, `{"reference":"bank-1"}`)
	f.refused("cannot move from CONFIRMED", "kredit_app", buyer, "", `UPDATE app.bank_debit_enrollments SET state='DRAFT' WHERE reference=$1`, ref)
}

func TestBankRegistrationKeepsItsAnswer(t *testing.T) {
	f := newOwnershipFixture(t)
	org := f.business()
	id := uuid.NewString()[:8]
	const start = `INSERT INTO app.settlement_registrations(id,organization_id,provider,connection_identity,bank_code,account_last4,state,result) VALUES(rpad($1,64,'0'),$2::uuid,'fixture',repeat('a',64),'058','1234',$3,$4::jsonb)`
	f.sees(1, "kredit_app", "", org, start, id, org, "STARTED", nil)
	f.refused("must start without a result", "kredit_app", "", org, start, id, org, "REGISTERED", `{}`)
	f.exec(start, id, org, "STARTED", nil)
	const answer = `UPDATE app.settlement_registrations SET state=$2,result=$3::jsonb WHERE id=rpad($1,64,'0')`
	f.sees(1, "kredit_app", "", org, answer, id, "READY", nil)
	f.sees(1, "kredit_app", "", org, answer, id, "MISMATCHED", `{"provider_reference":"one"}`)
	f.exec(answer, id, "MISMATCHED", `{"provider_reference":"one"}`)
	f.sees(1, "kredit_app", "", org, answer, id, "REGISTERED", `{"provider_reference":"one"}`)
	f.refused("cannot be changed", "kredit_app", "", org, answer, id, "REGISTERED", `{"provider_reference":"two"}`)
	f.refused("cannot be moved", "kredit_app", "", org, `UPDATE app.settlement_registrations SET state='REGISTERED',account_last4='9999' WHERE id=rpad($1,64,'0')`, id)
}

func TestCustomerImportKeepsItsFile(t *testing.T) {
	f := newOwnershipFixture(t)
	org, owner, other := f.business(), f.user(), f.user()
	f.member(owner, org)
	id := uuid.NewString()
	const create = `INSERT INTO app.distributor_import_batches(id,organization_id,source_hash,payload_hash,payload_ciphertext,row_count,created_by) VALUES($1::uuid,$2::uuid,repeat('a',64),decode(repeat('00',32),'hex'),'\x00',1,$3::uuid)`
	f.sees(1, "kredit_app", owner, org, create, id, org, owner)
	f.refused("your own draft", "kredit_app", owner, org, create, id, org, other)
	f.exec(create, id, org, owner)
	const approve = `UPDATE app.distributor_import_batches SET state='approved',approved_by=$2::uuid,approved_at=now() WHERE id=$1::uuid`
	f.sees(1, "kredit_app", owner, org, approve, id, owner)
	f.refused("in your own name", "kredit_app", owner, org, approve, id, other)
	f.refused("cannot move from draft", "kredit_app", owner, org, `UPDATE app.distributor_import_batches SET state='completed' WHERE id=$1::uuid`, id)
	f.exec(approve, id, owner)
	f.sees(1, "kredit_app", owner, org, `UPDATE app.distributor_import_batches SET state='completed' WHERE id=$1::uuid`, id)
	f.refused("cannot be changed", "kredit_app", owner, org, `UPDATE app.distributor_import_batches SET row_count=2 WHERE id=$1::uuid`, id)
}

func TestOwnerFunctionsAnswerOnlyTheCaller(t *testing.T) {
	f := newOwnershipFixture(t)
	org, owner, stranger, support, finance := f.business(), f.user(), f.user(), f.staff("support_agent"), f.staff("finance_operator")
	f.member(owner, org)
	const acting = `SELECT 1 WHERE app.acting_for_business($1::uuid)`
	f.sees(1, "kredit_app", owner, org, acting, org)
	f.sees(1, "kredit_app", support, org, acting, org)
	f.sees(1, "kredit_worker", "", org, acting, org)
	f.sees(0, "kredit_app", stranger, org, acting, org)
	const version = `SELECT 1 WHERE app.idempotency_authority_version($1::uuid) IS NOT NULL`
	f.sees(1, "kredit_app", owner, "", version, owner)
	f.sees(0, "kredit_app", stranger, "", version, owner)
	for _, call := range []string{`SELECT app.mandate_unused_capacity($1::uuid)`, `SELECT app.organization_purchasing_profile($1::uuid)`, `SELECT app.purchasing_profile_organization($1::uuid)`, `SELECT app.can_purchase_organization($1::uuid)`, `SELECT app.fee_notice_scope('x','y',$1::text)`} {
		f.refused("permission denied", "kredit_app", owner, org, call, org)
	}
	const contacts = `SELECT 1 FROM app.operations_notice_recipients('user',$1::uuid)`
	f.sees(1, "kredit_app", f.staff("compliance_reviewer"), "", contacts, owner)
	f.sees(0, "kredit_app", support, "", contacts, owner)
	f.sees(0, "kredit_app", finance, "", contacts, owner)

	f.exec(`INSERT INTO app.fee_authorizations(organization_id,provider,state,ceiling_kobo,starts_at,ends_at,identity_fingerprint,consent_version,created_by) VALUES($1::uuid,'fixture','ready',20000,now(),now()+interval '1 day','x','x',$2::uuid)`, org, stranger)
	f.sees(0, "kredit_app", stranger, "", `SELECT 1 FROM app.fee_authorizations WHERE organization_id=$1::uuid`, org)
	f.sees(1, "kredit_app", stranger, "", `SELECT 1 FROM app.own_fee_consents() WHERE organization_id=$1::uuid`, org)
	f.sees(0, "kredit_app", owner, "", `SELECT 1 FROM app.own_fee_consents() WHERE organization_id=$1::uuid`, org)
}

// A new owner-rights function must also name the temporary schema last.
func TestOwnerFunctionsSearchTemporaryObjectsLast(t *testing.T) {
	f := newOwnershipFixture(t)
	rows, err := f.tx.Query(context.Background(), `SELECT p.oid::regprocedure::text FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
 WHERE n.nspname IN ('app','ledger') AND p.prosecdef AND NOT EXISTS(SELECT 1 FROM unnest(p.proconfig) c WHERE c ~ '^search_path=.*pg_temp"?$')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s does not search pg_temp last", name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// debt creates an active sale that is due now, with no notice to its buyer.
func (f ownershipFixture) debt() (supplier, buyer, business, obligation string) {
	supplier = f.business()
	buyer, business = f.buyer()
	sale, agreement, journal, schedule := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	obligation = uuid.NewString()
	f.exec(`INSERT INTO app.credit_requests(id,supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,created_by) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,3000,'cartons',current_date,now(),'ACTIVE',$3::uuid)`, sale, supplier, buyer, business)
	f.exec(`INSERT INTO app.agreement_versions(id,credit_request_id,version,canonical_json,document_hash,terms_version,privacy_version,created_by) VALUES($1::uuid,$2::uuid,1,'{}',$1,'v1','v1',$3::uuid)`, agreement, sale, buyer)
	f.exec(`INSERT INTO ledger.transactions(id,event_type,reference_type,reference_id,idempotency_key,effective_at) VALUES($1::uuid,'test','credit_request',$2,$1,now())`, journal, sale)
	f.exec(`INSERT INTO app.obligations(id,credit_request_id,agreement_version_id,supplier_organization_id,buyer_business_id,principal_kobo,currency,lifecycle_status,payment_status,outstanding_kobo,base_fee_kobo,ledger_transaction_id,activated_at) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5::uuid,3000,'NGN','ACTIVE','UNPAID',3000,0,$6::uuid,now())`, obligation, sale, agreement, supplier, business, journal)
	f.exec(`INSERT INTO app.repayment_schedules(id,obligation_id,schedule_type,timezone,allocation_policy,cadence,grace_hours,status) VALUES($1::uuid,$2::uuid,'equal','Africa/Lagos','due_date_order','custom',0,'ACTIVE')`, schedule, obligation)
	f.exec(`INSERT INTO app.schedule_items(schedule_id,sequence,principal_due_kobo,due_at,grace_hours,collection_at,state) VALUES($1::uuid,1,3000,now()-interval '1 day',0,now()-interval '1 day','OPEN')`, schedule)
	return supplier, buyer, business, obligation
}

func TestDebitWithoutNoticeSettingIsRefused(t *testing.T) {
	f := newOwnershipFixture(t)
	supplier, _, _, obligation := f.debt()
	const reserve = `INSERT INTO app.collection_reservations(obligation_id,outstanding_snapshot_version,reserved_amount_kobo,state,expires_at,idempotency_key) VALUES($1::uuid,1,3000,'PROCESSING',now()+interval '1 day',$1::text)`
	for _, role := range []string{"kredit_app", "kredit_worker"} {
		f.refused("confirmed delivery", role, "", supplier, reserve, obligation)
	}
	// A deployment without real debits says so.
	f.exec(`SELECT set_config('app.collection_notice_min_seconds','0',true)`)
	f.sees(1, "kredit_worker", "", supplier, reserve, obligation)
	// Proof held in the buyer's own notices satisfies the wait for background
	// work, which cannot read those notices itself.
	f.exec(`SELECT set_config('app.collection_notice_min_seconds','3600',true)`)
	f.refused("confirmed delivery", "kredit_worker", "", supplier, reserve, obligation)
	event, notice := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO app.outbox_events(id,aggregate_type,aggregate_id,event_type,payload,idempotency_key) SELECT $1::uuid,'collection',$2::text,'notification.requested','{}',app.collection_notice_key(i) FROM app.schedule_items i JOIN app.repayment_schedules s ON s.id=i.schedule_id WHERE s.obligation_id=$2::uuid`, event, obligation)
	f.exec(`INSERT INTO app.notifications(id,recipient_id,channel,template,template_version,event_reference,state,body,scheduled_at) SELECT $1::uuid,c.buyer_user_id,'email','test','v1','outbox:'||$2,'delivered','test',now() FROM app.obligations o JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE o.id=$3::uuid`, notice, event, obligation)
	f.exec(`INSERT INTO app.notification_delivery_receipts(channel,event_id,payload_hash,notification_id,received_at) VALUES('email',$1::text,repeat('a',64),$1::uuid,now()-interval '2 hours')`, notice)
	f.exec(`INSERT INTO app.collection_notice_acknowledgements(schedule_item_id,notification_id,receipt_channel,receipt_event_id,buyer_user_id,acknowledged_at) SELECT i.id,$1::uuid,'email',$1::text,c.buyer_user_id,now()-interval '2 hours' FROM app.schedule_items i JOIN app.repayment_schedules s ON s.id=i.schedule_id JOIN app.obligations o ON o.id=s.obligation_id JOIN app.credit_requests c ON c.id=o.credit_request_id WHERE o.id=$2::uuid`, notice, obligation)
	f.sees(1, "kredit_worker", "", supplier, reserve, obligation)
}

func TestSettlementRouteMustBeReviewed(t *testing.T) {
	f := newOwnershipFixture(t)
	supplier, _, _, obligation := f.debt()
	reservation, attempt := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO app.collection_reservations(id,obligation_id,outstanding_snapshot_version,reserved_amount_kobo,state,expires_at,idempotency_key) VALUES($1::uuid,$2::uuid,1,3000,'PROCESSING',now()+interval '1 day',$1::text)`, reservation, obligation)
	f.exec(`INSERT INTO app.collection_attempts(id,reservation_id,obligation_id,provider,external_reference,requested_amount_kobo,state) VALUES($1::uuid,$2::uuid,$3::uuid,'fixture',$1::text,3000,'PENDING')`, attempt, reservation, obligation)
	f.exec(`INSERT INTO app.settlement_registrations(id,organization_id,provider,connection_identity,bank_code,account_last4,state,result) VALUES(rpad($1,64,'0'),$2::uuid,'fixture',repeat('a',64),'058','1234','REGISTERED','{"provider_reference":"seller-bank"}')`, attempt[:8], supplier)
	f.exec(`INSERT INTO app.supplier_onboarding_profiles(organization_id,settlement_state,settlement_provider,settlement_provider_reference,settlement_account_last4) VALUES($1::uuid,'verified','fixture','seller-bank','1234')`, supplier)
	const save = `INSERT INTO app.collection_settlement_routes(attempt_id,obligation_id,supplier_organization_id,route) VALUES($1::uuid,$2::uuid,$3::uuid,jsonb_build_object('provider','fixture','connection',repeat('a',64),'destination',$4::text))`
	for _, role := range []string{"kredit_app", "kredit_worker"} {
		f.sees(1, role, "", supplier, save, attempt, obligation, supplier, "seller-bank")
		f.refused("was not reviewed", role, "", supplier, save, attempt, obligation, supplier, "other-bank")
	}
	f.refused("another debit", "kredit_worker", "", supplier, save, attempt, obligation, f.business(), "seller-bank")
	f.sees(1, "kredit_app", f.staff("platform_admin"), "", `SELECT 1 FROM app.collection_attempts WHERE id=$1::uuid`, attempt)
	f.sees(0, "kredit_app", f.staff("support_agent"), "", `SELECT 1 FROM app.collection_attempts WHERE id=$1::uuid`, attempt)
}

func TestBankPermissionLookupNeedsAParty(t *testing.T) {
	f := newOwnershipFixture(t)
	supplier, owner, stranger := f.business(), f.user(), f.user()
	f.member(owner, supplier)
	buyer, business := f.buyer()
	mandate := f.permission(business, 1_000_000)
	f.exec(`UPDATE app.payment_mandates SET supplier_organization_id=$2::uuid WHERE id=$1::uuid`, mandate, supplier)
	const lookup = `SELECT 1 FROM app.trade_line_mandate_cover($1::uuid,$2::uuid,$3::uuid,$4::uuid)`
	f.sees(1, "kredit_app", owner, supplier, lookup, mandate, buyer, business, supplier)
	f.sees(1, "kredit_app", buyer, "", lookup, mandate, buyer, business, supplier)
	f.sees(0, "kredit_app", stranger, supplier, lookup, mandate, buyer, business, supplier)
	f.sees(0, "kredit_app", stranger, "", lookup, mandate, buyer, business, supplier)
	const unused = `SELECT 1 WHERE app.own_mandate_unused_capacity($1::uuid)=1000000`
	f.sees(1, "kredit_app", buyer, "", unused, mandate)
	f.sees(0, "kredit_app", owner, supplier, unused, mandate)
}

func TestOfferRatesMustBeWholeNumbers(t *testing.T) {
	f := newOwnershipFixture(t)
	supplier := f.business()
	buyer, business := f.buyer()
	const offer = `INSERT INTO app.credit_requests(supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,created_by,fee_terms) VALUES($1::uuid,$2::uuid,$3::uuid,3000,'cartons',current_date+7,now()+interval '7 days','DRAFT',$2::uuid,$4::jsonb)`
	f.sees(1, "kredit", "", "", offer, supplier, buyer, business, `{"base_bps":50,"collection_bps":50,"policy_revision":0}`)
	for _, terms := range []string{`{"base_bps":null,"collection_bps":50,"policy_revision":1}`, `{"base_bps":"50","collection_bps":50,"policy_revision":1}`, `{"base_bps":1.5,"collection_bps":50,"policy_revision":1}`, `{"base_bps":50,"collection_bps":1001,"policy_revision":1}`, `{"base_bps":50,"collection_bps":50,"policy_revision":null}`} {
		f.refused("invalid fee terms", "kredit", "", "", offer, supplier, buyer, business, terms)
	}
}
