package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

// InstallResourceEpoch is an offline operator operation, never an admin HTTP
// action. The caller additionally attests that old processes are stopped and
// their infrastructure leases have expired. Durable fences remain authoritative.
func (m *Managed) InstallResourceEpoch(parent context.Context, expected int64, previous, actor string) (cp.State, error) {
	var state cp.State
	if expected <= 0 || previous == "" || previous == m.epoch || actor == "" {
		return state, llm.Invalid("expected state, old epoch and operator identity are required")
	}
	err := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT revision,desired_revision,resource_epoch,draining,updated_at FROM "+m.table("gateway_state")+" WHERE id=1 FOR UPDATE").Scan(&state.Revision, &state.DesiredRevision, &state.ResourceEpoch, &state.Draining, &state.UpdatedAt)
		if err != nil {
			return err
		}
		if state.Revision != expected || state.ResourceEpoch != previous || !state.Draining {
			return llm.Failure("conflict", "resource installation requires the expected drained state", 409)
		}
		var active bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM "+m.table("gateway_instances")+" WHERE heartbeat_at>clock_timestamp()-interval '30 seconds') OR EXISTS(SELECT 1 FROM "+m.table("gateway_requests")+" WHERE status='running') OR EXISTS(SELECT 1 FROM "+m.table("gateway_attempts")+" WHERE state IN ('prepared','dispatched'))").Scan(&active); err != nil {
			return err
		}
		if active {
			return llm.Failure("conflict", "stop old replicas and reconcile expired in-flight intents before installation", 409)
		}
		revision, err := m.revision(ctx, tx, state.DesiredRevision)
		if err != nil {
			return err
		}
		if err = m.ValidateDocument(revision.Document); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, "UPDATE "+m.table("gateway_state")+" SET resource_epoch=$1,revision=revision+1,updated_at=now() WHERE id=1 RETURNING revision,desired_revision,resource_epoch,draining,updated_at", m.epoch).Scan(&state.Revision, &state.DesiredRevision, &state.ResourceEpoch, &state.Draining, &state.UpdatedAt); err != nil {
			return err
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "resources.install", "gateway", map[string]any{"previous_epoch": previous, "resource_epoch": m.epoch, "revision": state.Revision})
	})
	return state, err
}
