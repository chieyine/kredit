-- +goose Up
-- These tables hold customer data or staff decisions, and until now any query
-- from the application role could read all of them. Each now belongs to a
-- person, a business, or current platform staff.
--
-- FORCE ROW LEVEL SECURITY is deliberately not used: the application and worker
-- never own these tables, and the narrow owner functions rely on owner access.
-- +goose StatementBegin
CREATE FUNCTION app.is_platform_staff(actor uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog,app AS $$
 SELECT app.has_admin_role(actor,ARRAY['support_agent','compliance_reviewer','dispute_reviewer','platform_admin','finance_operator','policy_manager','approver','access_administrator','platform_owner'])
$$;
REVOKE ALL ON FUNCTION app.is_platform_staff(uuid) FROM PUBLIC;
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_app') THEN GRANT EXECUTE ON FUNCTION app.is_platform_staff(uuid) TO kredit_app; END IF;
 IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='kredit_worker') THEN GRANT EXECUTE ON FUNCTION app.is_platform_staff(uuid) TO kredit_worker; END IF;
END $$;
-- +goose StatementEnd

-- Support cases and their messages.
DROP POLICY support_case_runtime_access ON app.support_cases;
CREATE POLICY support_case_read ON app.support_cases FOR SELECT USING(organization_id=app.current_organization_id() OR opened_by=app.current_user_id() OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY support_case_open ON app.support_cases FOR INSERT WITH CHECK(opened_by=app.current_user_id() AND (organization_id IS NOT DISTINCT FROM app.current_organization_id() OR app.is_platform_staff(app.current_user_id())));
CREATE POLICY support_case_update ON app.support_cases FOR UPDATE USING(app.current_user_id() IS NOT NULL AND (organization_id=app.current_organization_id() OR app.has_admin_role(app.current_user_id(),ARRAY['support_agent','platform_admin','platform_owner'])));
DROP POLICY support_case_event_runtime_access ON app.support_case_events;
CREATE POLICY support_case_event_read ON app.support_case_events FOR SELECT USING(EXISTS(SELECT 1 FROM app.support_cases c WHERE c.id=case_id));
CREATE POLICY support_case_event_write ON app.support_case_events FOR INSERT WITH CHECK(actor_id=app.current_user_id() AND EXISTS(SELECT 1 FROM app.support_cases c WHERE c.id=case_id));

-- Write-offs and fee waivers.
DROP POLICY operation_action_support_access ON app.operation_actions;
DROP POLICY operation_action_worker_access ON app.operation_actions;
DROP POLICY operation_runtime_access ON app.operation_actions;
CREATE POLICY operation_action_read ON app.operation_actions FOR SELECT USING(organization_id=app.current_organization_id() OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY operation_action_write ON app.operation_actions FOR INSERT WITH CHECK(organization_id=app.current_organization_id()
 AND (actor_user_id=app.current_user_id()
  -- An approver applies another person's open proposal, recorded in the
  -- proposer's name with the approver beside it.
  OR (metadata->>'approved_by'=app.current_user_id()::text
   AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','approver'])
   AND EXISTS(SELECT 1 FROM app.admin_change_requests c WHERE c.proposed_by=actor_user_id AND c.obligation_id=resource_id AND c.state='pending'))));

-- The payment provider's own reference for a buyer.
DROP POLICY provider_customer_runtime ON app.provider_customer_bindings;
CREATE POLICY provider_customer_read ON app.provider_customer_bindings FOR SELECT USING(buyer_user_id=app.current_user_id() OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer']));
CREATE POLICY provider_customer_write ON app.provider_customer_bindings FOR INSERT WITH CHECK(buyer_user_id=app.current_user_id());

-- Proposed financial changes: staff propose and approve; the buyer concerned
-- reads and answers their own.
DROP POLICY admin_workflow_runtime ON app.admin_change_requests;
CREATE POLICY admin_change_read ON app.admin_change_requests FOR SELECT USING(buyer_id=app.current_user_id() OR app.is_platform_staff(app.current_user_id()));
CREATE POLICY admin_change_propose ON app.admin_change_requests FOR INSERT WITH CHECK(proposed_by=app.current_user_id() AND app.is_platform_staff(app.current_user_id()));
CREATE POLICY admin_change_decide ON app.admin_change_requests FOR UPDATE USING(buyer_id=app.current_user_id() OR app.is_platform_staff(app.current_user_id()));
DROP POLICY admin_workflow_runtime ON app.admin_change_events;
CREATE POLICY admin_change_event_read ON app.admin_change_events FOR SELECT USING(EXISTS(SELECT 1 FROM app.admin_change_requests c WHERE c.id=change_id));
CREATE POLICY admin_change_event_write ON app.admin_change_events FOR INSERT WITH CHECK(actor_id=app.current_user_id() AND EXISTS(SELECT 1 FROM app.admin_change_requests c WHERE c.id=change_id));

-- A legal hold is not disclosed to the person it concerns.
DROP POLICY legal_hold_runtime ON app.legal_holds;
CREATE POLICY legal_hold_staff ON app.legal_holds USING(app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer'])) WITH CHECK(created_by=app.current_user_id() AND app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','compliance_reviewer']));

-- Operator commands and their results.
DROP POLICY operations_commands_runtime ON app.operations_commands;
CREATE POLICY operations_command_read ON app.operations_commands FOR SELECT USING(app.is_platform_staff(app.current_user_id()));
CREATE POLICY operations_command_write ON app.operations_commands FOR INSERT WITH CHECK(requested_by=app.current_user_id() AND app.is_platform_staff(app.current_user_id()));
DROP POLICY operations_command_events_runtime ON app.operations_command_events;
CREATE POLICY operations_command_event_read ON app.operations_command_events FOR SELECT USING(EXISTS(SELECT 1 FROM app.operations_commands c WHERE c.id=command_id));
CREATE POLICY operations_command_event_write ON app.operations_command_events FOR INSERT WITH CHECK(EXISTS(SELECT 1 FROM app.operations_commands c WHERE c.id=command_id));

-- Everyone may see their own platform roles. Only the people who manage access
-- or suspend accounts may see anyone else's.
DROP POLICY platform_role_read ON app.platform_role_assignments;
CREATE POLICY platform_role_read ON app.platform_role_assignments FOR SELECT USING(user_id=app.current_user_id() OR (current_user='kredit_worker' AND app.current_user_id() IS NULL) OR app.has_admin_role(app.current_user_id(),ARRAY['platform_owner','platform_admin','access_administrator']));

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'Tenant isolation requires forward recovery'; END $$;
-- +goose StatementEnd
