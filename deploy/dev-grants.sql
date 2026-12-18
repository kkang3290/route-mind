-- DEVELOPMENT grant job, run as route_mind_migrator after every migration job.
-- In production substitute the reviewed schema/role and explicit table list.
GRANT USAGE ON SCHEMA public TO route_mind_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
  public.agent_runs, public.agent_steps, public.agent_tool_calls,
  public.request_idempotency,
  public.gateway_tenants, public.gateway_projects, public.gateway_principals,
  public.gateway_keys, public.gateway_revisions, public.gateway_state,
  public.gateway_instances, public.gateway_requests, public.gateway_attempts,
  public.gateway_accounts, public.gateway_reservations, public.gateway_ledger,
  public.gateway_sessions, public.gateway_login_attempts, public.gateway_audit,
  public.gateway_usage_daily,
  public.gateway_users,
  public.gateway_roles,
  public.gateway_groups,
  public.gateway_members,
  public.gateway_bindings,
  public.gateway_invitations,
  public.gateway_request_ids, public.gateway_attempt_ids,
  public.gateway_holds, public.gateway_budget_credits,
  public.gateway_exports,
  public.gateway_outbox,
  public.gateway_minute_accounts, public.gateway_outbox_quarantine,
  public.gateway_run_slots, public.gateway_deployment_bindings TO route_mind_app;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO route_mind_app;
GRANT SELECT ON TABLE public.schema_migrations TO route_mind_app;
REVOKE INSERT, UPDATE, DELETE ON TABLE public.schema_migrations FROM route_mind_app;
GRANT SELECT ON public.gateway_facts, public.gateway_delivery_facts, public.gateway_report_facts TO route_mind_app;
GRANT EXECUTE ON FUNCTION public.gateway_credit(text,text,timestamptz,smallint,bigint,bigint) TO route_mind_app;
