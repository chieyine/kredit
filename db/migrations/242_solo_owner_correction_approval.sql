-- +goose Up
-- Allow the platform_owner to review and decide their own correction request
-- when platform governance is in solo_owner mode, matching businesspolicy,
-- operations/approvals, and usercontrol/privacy_requests.

DROP POLICY IF EXISTS correction_review ON app.correction_requests;
CREATE POLICY correction_review ON app.correction_requests FOR UPDATE
 USING(organization_id=app.current_organization_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer']))
 WITH CHECK(
  requested_by<>app.current_user_id()
  OR (app.current_governance_mode()='solo_owner' AND app.is_platform_owner(app.current_user_id()))
 );

DROP POLICY IF EXISTS correction_decision_write ON app.correction_decisions;
CREATE POLICY correction_decision_write ON app.correction_decisions FOR INSERT WITH CHECK(
 reviewer_id=app.current_user_id()
 AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer'])
 AND EXISTS(
  SELECT 1 FROM app.correction_requests r
  WHERE r.id=request_id
   AND r.organization_id=app.current_organization_id()
   AND (
    r.requested_by<>app.current_user_id()
    OR (app.current_governance_mode()='solo_owner' AND app.is_platform_owner(app.current_user_id()))
   )
   AND r.state=outcome
 )
);

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Solo-owner correction policy update requires forward recovery'; END $$;
-- +goose StatementEnd
