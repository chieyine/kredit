package db

import (
	"testing"

	"github.com/google/uuid"
)

func (f ownershipFixture) staff(role string) string {
	id := f.user()
	f.exec(`INSERT INTO app.platform_role_assignments(user_id,role,granted_by,reason) VALUES($1::uuid,$2,$1::uuid,'Workflow fixture')`, id, role)
	return id
}

func (f ownershipFixture) buyer() (user, business string) {
	user, business = f.user(), uuid.NewString()
	f.exec(`INSERT INTO app.businesses(id,owner_user_id,legal_name,business_type,business_address,industry) VALUES($1::uuid,$2::uuid,'Workflow buyer','limited_company','Lagos','retail')`, business, user)
	return user, business
}

func (f ownershipFixture) permission(business string, ceiling int64) string {
	id := uuid.NewString()
	f.exec(`INSERT INTO app.payment_mandates(id,buyer_subject_type,buyer_subject_id,provider,provider_mandate_id,mandate_type,amount_ceiling_kobo,state,accepted_disclosure_version,starts_at,ends_at) VALUES($1::uuid,'business',$2::uuid,'mock',$1::text,'variable',$3,'active','v1',now()-interval '1 day',now()+interval '1 year')`, id, business, ceiling)
	return id
}

const insertLine = `INSERT INTO app.trade_lines(id,supplier_organization_id,buyer_user_id,buyer_business_id,approved_limit_kobo,available_limit_kobo,cadence,default_grace_hours,start_at,end_at,state,mandate_id,mandate_active,terms_version) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,$5,'monthly',0,now(),now()+interval '90 days','ACTIVE',$6::uuid,true,'v1')`

// Lines and sales are written as the schema owner because these guards apply to
// every role, whatever the row rules allow.
func TestBankPermissionCannotBePromisedTwice(t *testing.T) {
	f := newOwnershipFixture(t)
	supplier := f.business()
	user, business := f.buyer()
	mandate := f.permission(business, 1_000_000)
	const committed = "already committed to other purchases"
	f.refused(committed, "none", user, supplier, insertLine, uuid.NewString(), supplier, user, business, int64(1_000_001), mandate)
	line := uuid.NewString()
	f.exec(insertLine, line, supplier, user, business, int64(700_000), mandate)
	f.refused(committed, "none", user, supplier, `UPDATE app.trade_lines SET approved_limit_kobo=1000001,available_limit_kobo=1000001 WHERE id=$1::uuid`, line)

	const sale = `INSERT INTO app.credit_requests(id,supplier_organization_id,buyer_user_id,buyer_business_id,principal_kobo,goods_description,due_date,collection_at,state,mandate_id,created_by) VALUES($1::uuid,$2::uuid,$3::uuid,$4::uuid,$5,'cartons',current_date+7,now()+interval '8 days',$6,$7::uuid,$3::uuid)`
	f.refused(committed, "none", user, supplier, sale, uuid.NewString(), supplier, user, business, int64(300_001), "DRAFT", mandate)
	id := uuid.NewString()
	f.exec(sale, id, supplier, user, business, int64(300_000), "DRAFT", mandate)
	f.refused(committed, "none", user, supplier, `UPDATE app.credit_requests SET principal_kobo=300001 WHERE id=$1::uuid`, id)
	// A cancelled sale gives its room back, and cannot take it again once used.
	f.exec(`UPDATE app.credit_requests SET state='CANCELLED' WHERE id=$1::uuid`, id)
	f.exec(sale, uuid.NewString(), supplier, user, business, int64(300_000), "DRAFT", mandate)
	f.refused(committed, "none", user, supplier, `UPDATE app.credit_requests SET state='DRAFT' WHERE id=$1::uuid`, id)
}

func TestTradeLineCapCountsEverySupplier(t *testing.T) {
	f := newOwnershipFixture(t)
	first, second := f.business(), f.business()
	user, business := f.buyer()
	f.exec(insertLine, uuid.NewString(), first, user, business, int64(600_000), f.permission(business, 1_000_000))
	const allows = `SELECT 1 WHERE app.trade_line_cap_allows($1::uuid,$2,1000000)`
	f.sees(0, "kredit_app", f.user(), second, `SELECT 1 FROM app.trade_lines WHERE buyer_business_id=$1::uuid`, business)
	f.sees(1, "kredit_app", user, second, allows, business, int64(400_000))
	f.sees(0, "kredit_app", user, second, allows, business, int64(400_001))
	f.sees(0, "kredit_app", user, second, allows, business, int64(0))
}

func TestVerificationAndBankIntentsStartUnconfirmed(t *testing.T) {
	f := newOwnershipFixture(t)
	user, business := f.buyer()
	const verification = `INSERT INTO app.buyer_verification_intents(user_id,subject_type,subject_id,provider,state,provider_reference) VALUES($1::uuid,'business',$2::uuid,'mock',$3,$4)`
	f.refused("must start unverified", "kredit_app", user, "", verification, user, business, "CREATED", "forged")
	f.sees(1, "kredit_app", user, "", verification, user, business, "NEW", nil)
	const bank = `INSERT INTO app.mandate_authorization_intents(user_id,business_id,provider,purpose,reference,input,state,provider_reference) VALUES($1::uuid,$2::uuid,'mock','purchase',$5,'{}',$3,$4)`
	f.refused("must start unconfirmed", "kredit_app", user, "", bank, user, business, "CONFIRMED", "forged", uuid.NewString())

	intent := uuid.NewString()
	f.exec(`INSERT INTO app.buyer_verification_intents(id,user_id,subject_type,subject_id,provider,state,started_at) VALUES($1::uuid,$2::uuid,'business',$3::uuid,'mock','STARTED',now())`, intent, user, business)
	f.refused("provider evidence review is required", "kredit_app", user, "", `UPDATE app.buyer_verification_intents SET state='NEW',resolved_by=$2::uuid,resolution_note='Looks fine to me',resolved_at=now() WHERE id=$1::uuid`, intent, user)
	f.refused("saved provider response", "kredit_app", user, "", `UPDATE app.buyer_verification_intents SET state='CREATED',provider_reference='forged' WHERE id=$1::uuid`, intent)
}

func TestSellersCannotApproveTheirOwnFees(t *testing.T) {
	f := newOwnershipFixture(t)
	seller, org, owner := f.user(), f.business(), f.staff("platform_owner")
	f.exec(`INSERT INTO app.memberships(organization_id,user_id,role,status) VALUES($1::uuid,$2::uuid,'owner','active')`, org, seller)
	const approval = `INSERT INTO app.invoice_billing_approvals(organization_id,billing_reference,payment_instructions,approved_by) VALUES($1::uuid,'KRD-TEST','Pay by transfer to the account shown',$2::uuid)`
	f.refused("row-level security", "kredit_app", seller, org, approval, org, seller)
	f.refused("row-level security", "kredit_app", owner, org, approval, org, seller)
	f.sees(1, "kredit_app", owner, org, approval, org, owner)

	const permission = `INSERT INTO app.fee_authorizations(id,organization_id,provider,state,ceiling_kobo,starts_at,ends_at,identity_fingerprint,consent_version,created_by,approved_by,approved_at,mandate_reference) VALUES($1::uuid,$2::uuid,'mock',$3,1000000,now(),now()+$4::interval,'fingerprint','v1',$5::uuid,$6::uuid,CASE WHEN $6::uuid IS NULL THEN NULL ELSE now() END,'')`
	f.refused("must start unapproved", "kredit_app", seller, org, permission, uuid.NewString(), org, "ready", "1 year", seller, seller)
	f.refused("fee_authorizations_period_check", "kredit_app", seller, org, permission, uuid.NewString(), org, "customer_pending", "-1 day", seller, nil)
	id := uuid.NewString()
	f.exec(permission, id, org, "mandate_pending", "1 year", seller, nil)
	f.refused("super-admin fee approval required", "kredit_app", seller, org, `UPDATE app.fee_authorizations SET state='ready',mandate_reference='m',approved_by=$2::uuid,approved_at=now() WHERE id=$1::uuid`, id, seller)

	invoice := uuid.NewString()
	f.exec(`INSERT INTO app.fee_invoices(id,organization_id,billing_reference,cycle,period_end,due_at,business_name,business_address,payment_instructions) VALUES($1::uuid,$2::uuid,'KRD-TEST','monthly',now(),now()+interval '7 days','Fee fixture','Lagos','Pay by transfer')`, invoice, org)
	const debit = `INSERT INTO app.fee_debits(organization_id,authorization_id,invoice_id,amount_kobo,state) VALUES($1::uuid,$2::uuid,$3::uuid,20000,$4)`
	f.refused("must start pending", "kredit_worker", "", org, debit, org, id, invoice, "succeeded")
	f.refused("needs an approved permission", "kredit_worker", "", org, debit, org, id, invoice, "pending")
}

func TestConsumerSalesFollowTheirSteps(t *testing.T) {
	f := newOwnershipFixture(t)
	seller, org, buyer := f.user(), f.business(), f.user()
	f.exec(`INSERT INTO app.memberships(organization_id,user_id,role,status) VALUES($1::uuid,$2::uuid,'owner','active')`, org, seller)
	const offer = `INSERT INTO app.consumer_sales(id,organization_id,created_by,target_type,target_value,terms,agreement_hash,state) VALUES($1::uuid,$2::uuid,$3::uuid,'email',$4,'{}','hash',$5)`
	f.refused("must start as an offer", "kredit_app", seller, org, offer, uuid.NewString(), org, seller, buyer+"@ownership.test", "completed")
	id := uuid.NewString()
	f.exec(offer, id, org, seller, buyer+"@ownership.test", "offered")
	f.refused("SQLSTATE", "kredit_app", seller, org, `UPDATE app.consumer_sales SET state='completed',received_at=now(),version=version+1 WHERE id=$1::uuid`, id)
	f.refused("SQLSTATE", "kredit_app", seller, org, `UPDATE app.consumer_sales SET state='active',buyer_user_id=$2::uuid,accepted_at=now(),version=version+1 WHERE id=$1::uuid`, id, seller)
	f.refused("changed; refresh", "kredit_app", seller, org, `UPDATE app.consumer_sales SET state='cancelled' WHERE id=$1::uuid`, id)
	f.sees(1, "kredit_app", seller, org, `UPDATE app.consumer_sales SET state='cancelled',version=version+1 WHERE id=$1::uuid`, id)
}

func TestSuspendedRetailerIsNotReady(t *testing.T) {
	f := newOwnershipFixture(t)
	org := f.business()
	f.exec(`UPDATE app.organizations SET status='suspended' WHERE id=$1::uuid`, org)
	f.sees(1, "none", "", org, `SELECT 1 WHERE NOT app.consumer_retailer_ready($1::uuid)`, org)
}

func TestAgentsCannotRaiseLimitsOrSkipThePayoutWait(t *testing.T) {
	f := newOwnershipFixture(t)
	agent := f.user()
	const enrol = `INSERT INTO app.dsa_agents(user_id,code,name,phone,bank_name,account_name,account_number,onboarding_limit,terms_version,bank_updated_at) VALUES($1::uuid,$2,'Agent Test','+2348000000000','Bank','Agent Test','0123456789',$3,'v1',now()-interval '30 days')`
	f.refused("Super Admin required", "kredit_app", agent, "", enrol, agent, "GRDTST1", 100000)
	f.sees(1, "kredit_app", agent, "", enrol, agent, "GRDTST1", 1)
	f.exec(enrol, agent, "GRDTST1", 1)
	f.sees(1, "kredit_app", agent, "", `WITH changed AS (UPDATE app.dsa_agents SET account_number='9876543210',version=version+1 WHERE user_id=$1::uuid RETURNING bank_updated_at) SELECT 1 FROM changed WHERE bank_updated_at=now()`, agent)
	f.refused("Super Admin required", "kredit_app", agent, "", `UPDATE app.dsa_agents SET onboarding_limit=100000 WHERE user_id=$1::uuid`, agent)
}

func TestStaffCannotDemoteHigherRoles(t *testing.T) {
	f := newOwnershipFixture(t)
	owner, access := f.staff("platform_owner"), f.staff("access_administrator")
	f.refused("cannot be moved", "kredit_app", access, "", `UPDATE app.platform_role_assignments SET role='support_agent' WHERE user_id=$1::uuid`, owner)
	f.refused("higher platform authority", "kredit_app", access, "", `UPDATE app.platform_role_assignments SET expires_at=now() WHERE user_id=$1::uuid`, owner)
}
