//go:build integration

package postgres_test

import (
	"context"
	"testing"
)

func TestManagedSchemaKeepsAccountingIndependentFromRunCascade(t *testing.T) {
	_, pool, schema := setup(t)
	ctx := context.Background()
	for _, table := range []string{"gateway_tenants", "gateway_projects", "gateway_principals", "gateway_keys", "gateway_revisions", "gateway_deployment_bindings", "gateway_state", "gateway_requests", "gateway_attempts", "gateway_accounts", "gateway_reservations", "gateway_ledger", "gateway_sessions", "gateway_audit", "gateway_instances"} {
		var exists bool
		if e := pool.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", schema+"."+table).Scan(&exists); e != nil || !exists {
			t.Fatalf("required managed table %s missing: %v", table, e)
		}
	}
	var cascade bool
	e := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c JOIN pg_class t ON c.conrelid=t.oid JOIN pg_namespace n ON t.relnamespace=n.oid JOIN pg_class ref ON c.confrelid=ref.oid WHERE n.nspname=$1 AND t.relname IN ('gateway_attempts','gateway_ledger') AND ref.relname='agent_runs' AND c.confdeltype='c')`, schema).Scan(&cascade)
	if e != nil || cascade {
		t.Fatalf("accounting may cascade from run deletion: %v", e)
	}
}
