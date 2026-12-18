package postgres

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func entityTable(kind string) (table, parent string, ok bool) {
	switch kind {
	case "tenants":
		return "gateway_tenants", "", true
	case "projects":
		return "gateway_projects", "tenant_id", true
	case "principals":
		return "gateway_principals", "project_id", true
	}
	return "", "", false
}
func entityColumns(kind, parent string) string {
	p := "''::text"
	if parent != "" {
		p = parent
	}
	extra := "false,ARRAY[]::text[]"
	if kind == "principals" {
		extra = "allow_agent,server_tools"
	}
	return "id," + p + ",name,enabled,revision,policy,models,providers," + extra + ",created_at"
}
func scanEntity(row interface{ Scan(...any) error }, kind string) (cp.Entity, error) {
	var v cp.Entity
	var policy []byte
	v.Kind = kind
	e := row.Scan(&v.ID, &v.ParentID, &v.Name, &v.Enabled, &v.Revision, &policy, &v.Models, &v.Providers, &v.AllowAgent, &v.ServerTools, &v.CreatedAt)
	if e != nil {
		return v, e
	}
	e = json.Unmarshal(policy, &v.Policy)
	return v, e
}
func (m *Managed) Entity(parent context.Context, kind, id string) (cp.Entity, error) {
	table, p, ok := entityTable(kind)
	if !ok {
		return cp.Entity{}, llm.Failure("not_found", "resource type not found", 404)
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	v, e := scanEntity(m.db.QueryRow(ctx, "SELECT "+entityColumns(kind, p)+" FROM "+m.table(table)+" WHERE id=$1", id), kind)
	if errors.Is(e, pgx.ErrNoRows) {
		return v, llm.Failure("not_found", "resource not found", 404)
	}
	return v, managedErr(e)
}
func (m *Managed) PutEntity(parent context.Context, kind, id string, in cp.EntityInput, actor string) (cp.Entity, error) {
	var result cp.Entity
	table, p, ok := entityTable(kind)
	if !ok {
		return result, llm.Failure("not_found", "resource type not found", 404)
	}
	if e := in.Validate(); e != nil {
		return result, e
	}
	creating := id == ""
	if creating {
		id = in.ID
		if id == "" {
			id = cp.NewID(kind[:1])
		}
		if p != "" && in.ParentID == "" {
			return result, llm.Invalid("parent_id is required")
		}
	} else if in.Revision <= 0 {
		return result, llm.Invalid("positive revision is required")
	}
	if !cp.ValidID(id) {
		return result, llm.Invalid("invalid resource identity")
	}
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		policy, _ := json.Marshal(in.Policy)
		if creating {
			query := "INSERT INTO " + m.table(table) + " (id,name,policy,models,providers,enabled"
			args := []any{id, in.Name, policy, in.Models, in.Providers, in.Enabled}
			if p != "" {
				query += "," + p
				args = append(args, in.ParentID)
			}
			if kind == "principals" {
				query += ",allow_agent,server_tools"
				args = append(args, in.AllowAgent, nonNil(in.ServerTools))
			}
			query += ") VALUES($1,$2,$3,$4,$5,COALESCE($6::boolean,true)"
			if p != "" {
				query += ",$7"
			}
			if kind == "principals" {
				query += ",$8,$9"
			}
			query += ") RETURNING " + entityColumns(kind, p)
			var e error
			result, e = scanEntity(tx.QueryRow(ctx, query, args...), kind)
			if e != nil {
				return e
			}
		} else {
			old, e := scanEntity(tx.QueryRow(ctx, "SELECT "+entityColumns(kind, p)+" FROM "+m.table(table)+" WHERE id=$1 FOR UPDATE", id), kind)
			if errors.Is(e, pgx.ErrNoRows) {
				return llm.Failure("not_found", "resource not found", 404)
			}
			if e != nil {
				return e
			}
			if old.Revision != in.Revision {
				return llm.Failure("conflict", "resource revision changed", 409)
			}
			if in.ParentID != "" && in.ParentID != old.ParentID {
				return llm.Invalid("parent reassignment is not supported; create a new identity")
			}
			args := []any{id, in.Name, policy, in.Models, in.Providers, in.Enabled, in.Revision}
			query := "UPDATE " + m.table(table) + " SET name=$2,policy=$3,models=$4,providers=$5,enabled=COALESCE($6::boolean,enabled),revision=revision+1"
			if kind == "principals" {
				query += ",allow_agent=$8,server_tools=$9"
				args = append(args, in.AllowAgent, nonNil(in.ServerTools))
			}
			query += " WHERE id=$1 AND revision=$7 RETURNING " + entityColumns(kind, p)
			result, e = scanEntity(tx.QueryRow(ctx, query, args...), kind)
			if e != nil {
				return e
			}
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, kind+".save", id, map[string]any{"revision": result.Revision, "enabled": result.Enabled, "policy": result.Policy})
	})
	return result, e
}
func pageBound(q cp.Query) (limit int, cursor string, e error) {
	limit = q.Limit
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 200 {
		return 0, "", llm.Invalid("limit must be between 1 and 200")
	}
	if q.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || len(b) > 512 {
			return 0, "", llm.Invalid("invalid cursor")
		}
		cursor = string(b)
	}
	return limit, cursor, nil
}
func (m *Managed) Entities(parent context.Context, kind string, q cp.Query) (cp.Page[cp.Entity], error) {
	result := cp.Page[cp.Entity]{Data: []cp.Entity{}}
	table, p, ok := entityTable(kind)
	if !ok {
		return result, llm.Failure("not_found", "resource type not found", 404)
	}
	limit, cursor, e := pageBound(q)
	if e != nil {
		return result, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	query := "SELECT " + entityColumns(kind, p) + " FROM " + m.table(table) + " WHERE id>$1"
	args := []any{cursor, limit + 1}
	if q.ProjectID != "" {
		switch kind {
		case "projects":
			query += " AND id=$3"
		case "principals":
			query += " AND project_id=$3"
		case "tenants":
			query += " AND id IN (SELECT tenant_id FROM " + m.table("gateway_projects") + " WHERE id=$3)"
		}
		args = append(args, q.ProjectID)
	}
	query += " ORDER BY id LIMIT $2"
	rows, e := m.db.Query(ctx, query, args...)
	if e != nil {
		return result, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		v, e := scanEntity(rows, kind)
		if e != nil {
			return result, managedErr(e)
		}
		result.Data = append(result.Data, v)
	}
	if e = rows.Err(); e != nil {
		return result, managedErr(e)
	}
	if len(result.Data) > limit {
		result.Data = result.Data[:limit]
		result.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(result.Data[limit-1].ID))
	}
	return result, nil
}

const keyColumns = "id,principal_id,name,prefix,enabled,expires_at,revision,policy,models,providers,created_at"

func scanKey(row interface{ Scan(...any) error }) (cp.KeyInfo, error) {
	var k cp.KeyInfo
	var policy []byte
	e := row.Scan(&k.ID, &k.PrincipalID, &k.Name, &k.Prefix, &k.Enabled, &k.ExpiresAt, &k.Revision, &policy, &k.Models, &k.Providers, &k.CreatedAt)
	if e != nil {
		return k, e
	}
	e = json.Unmarshal(policy, &k.Policy)
	return k, e
}
func (m *Managed) Key(parent context.Context, id string) (cp.KeyInfo, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	k, e := scanKey(m.db.QueryRow(ctx, "SELECT "+keyColumns+" FROM "+m.table("gateway_keys")+" WHERE id=$1", id))
	if errors.Is(e, pgx.ErrNoRows) {
		return k, llm.Failure("not_found", "key not found", 404)
	}
	return k, managedErr(e)
}
func (m *Managed) Keys(parent context.Context, q cp.Query) (cp.Page[cp.KeyInfo], error) {
	result := cp.Page[cp.KeyInfo]{Data: []cp.KeyInfo{}}
	limit, cursor, e := pageBound(q)
	if e != nil {
		return result, e
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, e := m.db.Query(ctx, "SELECT "+keyColumns+" FROM "+m.table("gateway_keys")+" WHERE id>$1 AND ($3='' OR principal_id IN(SELECT id FROM "+m.table("gateway_principals")+" WHERE project_id=$3)) ORDER BY id LIMIT $2", cursor, limit+1, q.ProjectID)
	if e != nil {
		return result, managedErr(e)
	}
	defer rows.Close()
	for rows.Next() {
		k, e := scanKey(rows)
		if e != nil {
			return result, managedErr(e)
		}
		result.Data = append(result.Data, k)
	}
	if e = rows.Err(); e != nil {
		return result, managedErr(e)
	}
	if len(result.Data) > limit {
		result.Data = result.Data[:limit]
		result.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(result.Data[limit-1].ID))
	}
	return result, nil
}
func (m *Managed) insertKey(ctx context.Context, tx pgx.Tx, in cp.KeyInput) (cp.KeyCreated, error) {
	var out cp.KeyCreated
	if !cp.ValidID(in.PrincipalID) {
		return out, llm.Invalid("valid principal_id is required")
	}
	if e := (cp.EntityInput{Name: in.Name, Models: in.Models, Providers: in.Providers, Policy: in.Policy}).Validate(); e != nil {
		return out, e
	}
	if in.ExpiresAt != nil && (!in.ExpiresAt.After(time.Now()) || in.ExpiresAt.After(time.Now().Add(366*24*time.Hour))) {
		return out, llm.Invalid("key expiry must be in the future and within 366 days")
	}
	out.Secret = "rm_" + llm.NewAttemptID() + llm.NewAttemptID()
	id := cp.NewID("key")
	policy, _ := json.Marshal(in.Policy)
	k, e := scanKey(tx.QueryRow(ctx, "INSERT INTO "+m.table("gateway_keys")+" (id,principal_id,name,digest,prefix,expires_at,policy,models,providers) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING "+keyColumns, id, in.PrincipalID, in.Name, cp.Digest(out.Secret), out.Secret[:11], in.ExpiresAt, policy, in.Models, in.Providers))
	out.Key = k
	return out, e
}
func (m *Managed) CreateKey(parent context.Context, in cp.KeyInput, actor string) (cp.KeyCreated, error) {
	var out cp.KeyCreated
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		out, e = m.insertKey(ctx, tx, in)
		if e != nil {
			return e
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "keys.create", out.Key.ID, map[string]any{"principal_id": out.Key.PrincipalID, "prefix": out.Key.Prefix})
	})
	if e != nil {
		out.Secret = ""
	}
	return out, e
}
func (m *Managed) RevokeKey(parent context.Context, id string, revision int64, actor string) error {
	if revision <= 0 {
		return llm.Invalid("positive revision is required")
	}
	return m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		tag, e := tx.Exec(ctx, "UPDATE "+m.table("gateway_keys")+" SET enabled=false,revision=revision+1 WHERE id=$1 AND revision=$2", id, revision)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return llm.Failure("conflict", "key not found or revision changed", 409)
		}
		_, e = tx.Exec(ctx, `INSERT INTO `+m.table("gateway_audit")+`(project_id,actor,action,target,data)
 SELECT p.project_id,$1,'keys.revoke',k.id,jsonb_build_object('revision',k.revision)
 FROM `+m.table("gateway_keys")+` k JOIN `+m.table("gateway_principals")+` p ON p.id=k.principal_id WHERE k.id=$2`, actor, id)
		return e
	})
}
func (m *Managed) RotateKey(parent context.Context, id string, revision int64, revokeOld bool, actor string) (cp.KeyCreated, error) {
	var out cp.KeyCreated
	e := m.tx(parent, func(ctx context.Context, tx pgx.Tx) error {
		old, e := scanKey(tx.QueryRow(ctx, "SELECT "+keyColumns+" FROM "+m.table("gateway_keys")+" WHERE id=$1 FOR UPDATE", id))
		if e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return llm.Failure("not_found", "key not found", 404)
			}
			return e
		}
		if old.Revision != revision || !old.Enabled {
			return llm.Failure("conflict", "key revision changed or key is disabled", 409)
		}
		out, e = m.insertKey(ctx, tx, cp.KeyInput{PrincipalID: old.PrincipalID, Name: old.Name, ExpiresAt: old.ExpiresAt, Models: old.Models, Providers: old.Providers, Policy: old.Policy})
		if e != nil {
			return e
		}
		if revokeOld {
			if _, e = tx.Exec(ctx, "UPDATE "+m.table("gateway_keys")+" SET enabled=false,revision=revision+1 WHERE id=$1", id); e != nil {
				return e
			}
		}
		return audit(ctx, tx, m.table("gateway_audit"), actor, "keys.rotate", id, map[string]any{"new_key_id": out.Key.ID, "old_revoked": revokeOld})
	})
	if e != nil {
		out.Secret = ""
	}
	return out, e
}
