package postgres

import (
	"context"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"time"
)

// Heartbeat records a process boot ID, not a host name or other personal data.
// The last successfully applied revision remains visible alongside load errors.
func (m *Managed) Heartbeat(parent context.Context, v cp.Instance) error {
	if !cp.ValidID(v.ID) || v.ResourceEpoch != m.epoch || v.AppliedRevision != nil && *v.AppliedRevision <= 0 || v.ErrorCode != "" && !cp.ValidID(v.ErrorCode) {
		return llm.Invalid("invalid instance heartbeat")
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	_, e := m.db.Exec(ctx, "INSERT INTO "+m.table("gateway_instances")+" (id,applied_revision,resource_epoch,error_code) VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET applied_revision=EXCLUDED.applied_revision,resource_epoch=EXCLUDED.resource_epoch,error_code=EXCLUDED.error_code,heartbeat_at=clock_timestamp()", v.ID, v.AppliedRevision, v.ResourceEpoch, v.ErrorCode)
	return managedErr(e)
}
