package postgres

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func boundedDocument(d cp.Document) ([]byte, error) {
	b, e := json.Marshal(d)
	if e != nil || len(b) > 512<<10 || len(d.Models) > 256 {
		return nil, llm.Invalid("configuration document exceeds supported limits")
	}
	return b, nil
}
func (m *Managed) CreateDraft(parent context.Context, d cp.Document, source int64, actor string) (cp.Revision, error) {
	b, e := boundedDocument(d)
	if e != nil {
		return cp.Revision{}, e
	}
	var id int64
	e = m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var from *int64
		if source != 0 {
			if _, e := m.revision(ctx, tx, source); e != nil {
				return e
			}
			from = &source
		}
		if e := tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_revisions")+" (state,document,source_revision) VALUES('draft',$1,$2) RETURNING id", b, from).Scan(&id); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "config.draft.create", "gateway", map[string]any{"revision": id, "source_revision": from})
	})
	if e != nil {
		return cp.Revision{}, e
	}
	return m.Revision(parent, id)
}
func (m *Managed) SaveDraft(parent context.Context, id, version int64, d cp.Document, actor string) (cp.Revision, error) {
	b, e := boundedDocument(d)
	if e != nil {
		return cp.Revision{}, e
	}
	if version <= 0 {
		return cp.Revision{}, llm.Invalid("positive expected version is required")
	}
	e = m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		tag, e := tx.Exec(ctx, "UPDATE "+m.table("gateway_revisions")+" SET document=$3,version=version+1 WHERE id=$1 AND version=$2 AND state='draft'", id, version, b)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return llm.Failure("conflict", "draft changed or was already published", 409)
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "config.draft.save", "gateway", map[string]int64{"revision": id, "version": version + 1})
	})
	if e != nil {
		return cp.Revision{}, e
	}
	return m.Revision(parent, id)
}
func (m *Managed) stateForUpdate(ctx context.Context, tx pgx.Tx, expected int64) (cp.State, error) {
	var s cp.State
	e := tx.QueryRow(ctx, "SELECT revision,desired_revision,resource_epoch,draining,updated_at FROM "+m.table("gateway_state")+" WHERE id=1 FOR UPDATE").Scan(&s.Revision, &s.DesiredRevision, &s.ResourceEpoch, &s.Draining, &s.UpdatedAt)
	if e != nil {
		return s, e
	}
	if s.Revision != expected {
		return s, llm.Failure("conflict", "publication pointer changed; reload current state", 409)
	}
	if s.ResourceEpoch != m.epoch {
		return s, &llm.Error{Control: true, Code: "requires_drain", Status: 503, Message: "resource registry differs; operator drain/restart required"}
	}
	return s, nil
}
func (m *Managed) extractBindings(d cp.Document) (map[string]llm.Deployment, error) {
	c, e := llm.NewCatalog(d.Models)
	if e != nil {
		return nil, e
	}
	current := map[string]llm.Deployment{}
	for _, model := range c.Models() {
		for _, v := range model.Deployments {
			if old, ok := current[v.ID]; ok && (old.Provider != v.Provider || old.Upstream != v.Upstream || old.Resource != v.Resource) {
				return nil, llm.Invalid("deployment ID has multiple upstream bindings")
			}
			current[v.ID] = v
		}
	}
	return current, nil
}
func (m *Managed) validateBindings(ctx context.Context, tx pgx.Tx, d cp.Document) error {
	current, e := m.extractBindings(d)
	if e != nil {
		return e
	}
	if len(current) == 0 {
		return nil
	}
	ids := make([]string, 0, len(current))
	for id := range current {
		ids = append(ids, id)
	}
	rows, e := tx.Query(ctx, "SELECT deployment_id,provider,upstream,resource FROM "+m.table("gateway_deployment_bindings")+" WHERE deployment_id=ANY($1::text[])", ids)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var id, provider, upstream, resource string
		if e = rows.Scan(&id, &provider, &upstream, &resource); e != nil {
			return e
		}
		if n, ok := current[id]; ok && (n.Provider != provider || n.Resource != resource || n.Upstream != upstream) {
			return llm.Failure("conflict", "deployment binding is immutable; create a new deployment ID", 409)
		}
	}
	return rows.Err()
}
func (m *Managed) recordBindings(ctx context.Context, tx pgx.Tx, d cp.Document) error {
	current, e := m.extractBindings(d)
	if e != nil {
		return e
	}
	for _, v := range current {
		if _, e = tx.Exec(ctx, "INSERT INTO "+m.table("gateway_deployment_bindings")+"(deployment_id,provider,upstream,resource) VALUES($1,$2,$3,$4) ON CONFLICT(deployment_id) DO NOTHING", v.ID, v.Provider, v.Upstream, v.Resource); e != nil {
			return e
		}
	}
	return nil
}

// ValidateRevision checks both document safety and historical immutable bindings.
// Publication repeats all checks under its own CAS transaction.
func (m *Managed) ValidateRevision(parent context.Context, id int64) (cp.Revision, error) {
	var r cp.Revision
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		r, e = m.revision(ctx, tx, id)
		if e != nil {
			return e
		}
		if e = m.ValidateDocument(r.Document); e != nil {
			return e
		}
		return m.validateBindings(ctx, tx, r.Document)
	})
	return r, e
}
func (m *Managed) Publish(parent context.Context, id, version, expectedState int64, actor string) (cp.State, error) {
	var s cp.State
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		r, e := m.revision(ctx, tx, id)
		if e != nil {
			return e
		}
		if r.State != "draft" || r.Version != version {
			return llm.Failure("conflict", "draft changed or was already published", 409)
		}
		if e = m.ValidateDocument(r.Document); e != nil {
			return e
		}
		s, e = m.stateForUpdate(ctx, tx, expectedState)
		if e != nil {
			return e
		}
		if e = m.validateBindings(ctx, tx, r.Document); e != nil {
			return e
		}
		tag, e := tx.Exec(ctx, "UPDATE "+m.table("gateway_revisions")+" SET state='published',version=version+1,published_at=now() WHERE id=$1 AND version=$2 AND state='draft'", id, version)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return llm.Failure("conflict", "draft changed during validation", 409)
		}
		if e = m.recordBindings(ctx, tx, r.Document); e != nil {
			return e
		}
		previous := s.DesiredRevision
		if e = tx.QueryRow(ctx, "UPDATE "+m.table("gateway_state")+" SET desired_revision=$1,revision=revision+1,updated_at=now() WHERE id=1 RETURNING revision,desired_revision,resource_epoch,draining,updated_at", id).Scan(&s.Revision, &s.DesiredRevision, &s.ResourceEpoch, &s.Draining, &s.UpdatedAt); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "config.publish", "gateway", map[string]int64{"revision": id, "previous_revision": previous})
	})
	return s, e
}
func (m *Managed) Rollback(parent context.Context, target, expectedState int64, actor string) (cp.State, error) {
	var s cp.State
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		s, e = m.stateForUpdate(ctx, tx, expectedState)
		if e != nil {
			return e
		}
		r, e := m.revision(ctx, tx, target)
		if e != nil {
			return e
		}
		if r.State != "published" {
			return llm.Invalid("rollback target must be a published revision")
		}
		if e = m.ValidateDocument(r.Document); e != nil {
			return e
		}
		b, e := boundedDocument(r.Document)
		if e != nil {
			return e
		}
		var id int64
		if e = tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_revisions")+" (state,document,source_revision,published_at) VALUES('published',$1,$2,now()) RETURNING id", b, target).Scan(&id); e != nil {
			return e
		}
		previous := s.DesiredRevision
		if e = tx.QueryRow(ctx, "UPDATE "+m.table("gateway_state")+" SET desired_revision=$1,revision=revision+1,updated_at=now() WHERE id=1 RETURNING revision,desired_revision,resource_epoch,draining,updated_at", id).Scan(&s.Revision, &s.DesiredRevision, &s.ResourceEpoch, &s.Draining, &s.UpdatedAt); e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "config.rollback", "gateway", map[string]int64{"revision": id, "source_revision": target, "previous_revision": previous})
	})
	return s, e
}
func (m *Managed) SetDraining(parent context.Context, expected int64, draining bool, actor string) (cp.State, error) {
	var s cp.State
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		s, e = m.stateForUpdate(ctx, tx, expected)
		if e != nil {
			return e
		}
		e = tx.QueryRow(ctx, "UPDATE "+m.table("gateway_state")+" SET draining=$1,revision=revision+1,updated_at=now() WHERE id=1 RETURNING revision,desired_revision,resource_epoch,draining,updated_at", draining).Scan(&s.Revision, &s.DesiredRevision, &s.ResourceEpoch, &s.Draining, &s.UpdatedAt)
		if e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "config.drain", "gateway", map[string]bool{"draining": draining})
	})
	return s, e
}
