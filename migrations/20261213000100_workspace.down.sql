BEGIN;
DO $$ BEGIN
 IF EXISTS(SELECT FROM gateway_accounts WHERE bucket<>0) OR EXISTS(SELECT FROM gateway_users) OR EXISTS(SELECT FROM gateway_holds) OR EXISTS(SELECT FROM gateway_outbox) THEN
   RAISE EXCEPTION 'restore a verified backup or roll forward: workspace data exists';
 END IF;
END $$;
DROP TRIGGER gateway_credit_tenant ON gateway_tenants;
DROP TRIGGER gateway_credit_project ON gateway_projects;
DROP TRIGGER gateway_credit_group ON gateway_groups;
DROP FUNCTION gateway_reset_credits();
DROP FUNCTION gateway_credit(text,text,timestamptz,smallint,bigint,bigint);
DROP TABLE gateway_budget_credits;
DROP TRIGGER gateway_request_fact ON gateway_requests;
DROP TRIGGER gateway_attempt_fact ON gateway_attempts;
DROP FUNCTION gateway_enqueue();
DROP VIEW gateway_facts;
DROP TRIGGER gateway_release_slot ON agent_runs;
DROP FUNCTION gateway_release_slot();
ALTER TABLE agent_runs DROP COLUMN slot;
DROP INDEX agent_runs_owner_expiry,gateway_request_expiry,gateway_request_end,gateway_request_time,gateway_attempt_time,gateway_attempt_principal,gateway_hold_carry;
ALTER TABLE gateway_audit DROP COLUMN project_id;
ALTER TABLE gateway_sessions DROP COLUMN user_id;
DROP TABLE gateway_run_slots,gateway_holds,gateway_outbox,gateway_exports,gateway_invitations,gateway_members,gateway_bindings,gateway_groups,gateway_roles,gateway_users;
ALTER TABLE gateway_reservations DROP CONSTRAINT gateway_legacy_balance,DROP COLUMN bucket;
ALTER TABLE gateway_accounts DROP CONSTRAINT gateway_accounts_pkey,DROP COLUMN bucket,
 ADD PRIMARY KEY(scope_type,scope_id,metric,window_start);
ALTER TABLE gateway_reservations ADD FOREIGN KEY(scope_type,scope_id,metric,window_start)
 REFERENCES gateway_accounts(scope_type,scope_id,metric,window_start);
DROP TRIGGER gateway_register_request ON gateway_requests;
DROP TRIGGER gateway_register_attempt ON gateway_attempts;
DROP FUNCTION gateway_register_detail();
DROP FUNCTION gateway_extend_partitions(integer);
ALTER TABLE gateway_attempts DETACH PARTITION gateway_attempts_legacy;
ALTER TABLE gateway_requests DETACH PARTITION gateway_requests_legacy;
INSERT INTO gateway_requests_legacy SELECT * FROM gateway_requests;
INSERT INTO gateway_attempts_legacy SELECT * FROM gateway_attempts;
DROP TABLE gateway_attempts,gateway_requests;
ALTER TABLE gateway_requests_legacy RENAME TO gateway_requests;
ALTER TABLE gateway_attempts_legacy RENAME TO gateway_attempts;
ALTER TABLE gateway_attempts DROP CONSTRAINT gateway_attempts_request_id_fkey, ADD FOREIGN KEY(request_id) REFERENCES gateway_requests;
ALTER TABLE gateway_ledger DROP CONSTRAINT gateway_ledger_attempt_id_fkey,ADD FOREIGN KEY(attempt_id) REFERENCES gateway_attempts;
ALTER TABLE gateway_reservations DROP CONSTRAINT gateway_reservations_attempt_id_fkey,ADD FOREIGN KEY(attempt_id) REFERENCES gateway_attempts;
DROP TABLE gateway_request_ids,gateway_attempt_ids;
COMMIT;
