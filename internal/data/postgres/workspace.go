package postgres

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"golang.org/x/crypto/argon2"
)

func denied() error   { return llm.Failure("permission_denied", "没有此资源的操作权限", 403) }
func badLogin() error { return llm.Failure("unauthorized", "invalid login or expired session", 401) }
func (m *Managed) workspaceAudit(ctx context.Context, tx pgx.Tx, s cp.Session, project, action, target string) error {
	actor := s.UserID
	if actor == "" {
		actor = s.ID
	}
	_, err := tx.Exec(ctx, "INSERT INTO "+m.table("gateway_audit")+"(project_id,actor,action,target) VALUES(nullif($1,''),$2,$3,$4)", project, actor, action, target)
	return err
}

// A grant belongs to one membership generation. Rejoining never inherits the
// prior principal, keys, idempotency namespace or Run history.
func (m *Managed) loadAccess(ctx context.Context, s *cp.Session) error {
	s.AnalysisDays = m.analysisDays
	if s.UserID == "" {
		if err := m.db.QueryRow(ctx, "SELECT NOT platform_initialized FROM "+m.table("gateway_state")+" WHERE id=1").Scan(&s.Platform); err != nil {
			return managedErr(err)
		}
		if !s.Platform {
			return badLogin()
		}
		return nil
	}
	if err := m.db.QueryRow(ctx, "SELECT login,platform FROM "+m.table("gateway_users")+" WHERE id=$1 AND enabled AND password_hash IS NOT NULL", s.UserID).Scan(&s.Login, &s.Platform); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return badLogin()
		}
		return managedErr(err)
	}
	rows, e := m.db.Query(ctx, `SELECT p.tenant_id,p.id,g.id,n.id,g.name,array_agg(distinct perm ORDER BY perm),
 ARRAY(SELECT x FROM unnest(coalesce(g.models,n.models,p.models,t.models)) AS x
       WHERE coalesce(x=ANY(g.models),true) AND coalesce(x=ANY(n.models),true)
       AND coalesce(x=ANY(p.models),true) AND coalesce(x=ANY(t.models),true) ORDER BY x),
 ARRAY(SELECT x FROM unnest(coalesce(g.providers,n.providers,p.providers,t.providers)) AS x
       WHERE coalesce(x=ANY(g.providers),true) AND coalesce(x=ANY(n.providers),true)
       AND coalesce(x=ANY(p.providers),true) AND coalesce(x=ANY(t.providers),true) ORDER BY x),
 g.allow_agent AND n.allow_agent AND bool_or(perm='inference.use')
 FROM `+m.table("gateway_members")+` b JOIN `+m.table("gateway_groups")+` g ON g.id=b.group_id
 JOIN `+m.table("gateway_principals")+` n ON n.id=b.principal_id AND n.project_id=g.project_id
 JOIN `+m.table("gateway_projects")+` p ON p.id=g.project_id JOIN `+m.table("gateway_tenants")+` t ON t.id=p.tenant_id
 JOIN `+m.table("gateway_bindings")+` a ON a.group_id=g.id JOIN `+m.table("gateway_roles")+` r ON r.id=a.role_id
 CROSS JOIN LATERAL unnest(r.permissions) perm
 WHERE b.user_id=$1 AND b.active AND g.enabled AND p.enabled AND n.enabled AND t.enabled
 GROUP BY p.tenant_id,p.id,g.id,n.id,t.id ORDER BY g.id`, s.UserID)
	if e != nil {
		return managedErr(e)
	}
	s.Grants, e = pgx.CollectRows(rows, pgx.RowToStructByPos[cp.Grant])
	return managedErr(e)
}

// Resolve once per operation. A transaction must never borrow a second
// connection while it holds a row lock, including for tenant-wide grants.
type projectAccess struct {
	platform, tenant bool
	permissions      map[string]bool
}

func (a projectAccess) can(p string) bool { return a.platform || a.tenant || a.permissions[p] }
func (m *Managed) access(ctx context.Context, q rowQuery, s cp.Session, project string) (projectAccess, error) {
	a := projectAccess{platform: s.Platform}
	if a.platform || project == "" {
		return a, nil
	}
	a.permissions = make(map[string]bool)
	var tenants []string
	for _, g := range s.Grants {
		if g.ProjectID == project {
			for _, p := range g.Permissions {
				a.permissions[p] = true
			}
		}
		if slices.Contains(g.Permissions, "tenant.manage") {
			tenants = append(tenants, g.TenantID)
		}
	}
	if len(tenants) > 0 {
		err := q.QueryRow(ctx, "SELECT EXISTS(SELECT FROM "+m.table("gateway_projects")+" WHERE id=$1 AND tenant_id=ANY($2) AND enabled)", project, tenants).Scan(&a.tenant)
		if err != nil {
			return a, managedErr(err)
		}
	}
	return a, nil
}
func (a projectAccess) canGrant(permissions []string) bool {
	for _, p := range permissions {
		if !a.can(p) {
			return false
		}
	}
	return true
}

func (m *Managed) projects(ctx context.Context, s cp.Session, after string) ([]cp.ProjectView, error) {
	allowed := map[string][]string{}
	var ids, tenants []string
	for _, g := range s.Grants {
		ids = append(ids, g.ProjectID)
		allowed[g.ProjectID] = append(allowed[g.ProjectID], g.Permissions...)
		if slices.Contains(g.Permissions, "tenant.manage") {
			tenants = append(tenants, g.TenantID)
		}
	}
	rows, e := m.db.Query(ctx, "SELECT id,tenant_id,name FROM "+m.table("gateway_projects")+" WHERE id>$1 AND ($2 OR (enabled AND (id=ANY($3) OR tenant_id=ANY($4)))) ORDER BY id LIMIT 101", after, s.Platform, ids, tenants)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []cp.ProjectView{}
	for rows.Next() {
		var v cp.ProjectView
		if e = rows.Scan(&v.ID, &v.TenantID, &v.Name); e != nil {
			return nil, e
		}
		v.Permissions = slices.Clone(allowed[v.ID])
		if s.Platform || slices.Contains(tenants, v.TenantID) {
			v.Permissions = append(slices.Clone(cp.ProjectPermissions), "tenant.manage")
		}
		slices.Sort(v.Permissions)
		v.Permissions = slices.Compact(v.Permissions)
		out = append(out, v)
	}
	return out, rows.Err()
}

var hashSlots = make(chan struct{}, 4)

func password(ctx context.Context, raw string, salt []byte) (string, error) {
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	digest := argon2.IDKey([]byte(raw), salt, 2, 19456, 1, 32)
	return "argon2id-v1$" + base64.RawStdEncoding.EncodeToString(append(salt, digest...)), nil
}
func (m *Managed) VerifyPassword(ctx context.Context, login, raw string) (string, string, error) {
	var id, hash string
	e := m.db.QueryRow(ctx, "SELECT id,password_hash FROM "+m.table("gateway_users")+" WHERE login=$1 AND enabled AND password_hash IS NOT NULL", strings.ToLower(strings.TrimSpace(login))).Scan(&id, &hash)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return "", "", managedErr(e)
	}
	b, _ := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(hash, "argon2id-v1$"))
	if len(b) != 48 {
		b = make([]byte, 48)
	}
	actual, err := password(ctx, raw, b[:16])
	if err != nil {
		return "", "", managedErr(err)
	}
	if id == "" || subtle.ConstantTimeCompare([]byte(actual), []byte(hash)) != 1 {
		return "", "", badLogin()
	}
	return id, hash, nil
}
func (m *Managed) Activate(ctx context.Context, token, raw string) error {
	if len(token) != 64 || len(raw) < 12 || len(raw) > 256 {
		return llm.Invalid("激活码应为 64 位，密码长度为 12 至 256 字节")
	}
	digest := cp.Digest(token)
	// Verify invitation existence before spending Argon2id CPU and global hash slots.
	var exists bool
	if e := m.db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+m.table("gateway_invitations")+" WHERE digest=$1 AND expires_at>now())", digest).Scan(&exists); e != nil {
		return managedErr(e)
	}
	if !exists {
		return llm.Invalid("激活码无效或已过期")
	}
	salt := make([]byte, 16)
	if _, e := rand.Read(salt); e != nil {
		return managedErr(e)
	}
	hash, e := password(ctx, raw, salt)
	if e != nil {
		return managedErr(e)
	}
	return m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		// Serialize the bootstrap transition with issuing a replacement invitation.
		if _, e := tx.Exec(c, "SELECT id FROM "+m.table("gateway_state")+" WHERE EXISTS (SELECT FROM "+m.table("gateway_invitations")+" i JOIN "+m.table("gateway_users")+" u ON i.user_id=u.id WHERE i.digest=$1 AND u.platform) FOR UPDATE", digest); e != nil {
			return e
		}
		var uid string
		if e := tx.QueryRow(c, "DELETE FROM "+m.table("gateway_invitations")+" WHERE digest=$1 AND expires_at>now() RETURNING user_id", digest).Scan(&uid); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return llm.Invalid("激活码无效或已过期")
			}
			return e
		}
		var root bool
		if e := tx.QueryRow(c, "UPDATE "+m.table("gateway_users")+" SET password_hash=$1,revision=revision+1 WHERE id=$2 AND enabled RETURNING platform", hash, uid).Scan(&root); e != nil {
			if errors.Is(e, pgx.ErrNoRows) {
				return llm.Failure("permission_denied", "账号已禁用", 403)
			}
			return e
		}
		if root {
			if _, err := tx.Exec(c, "UPDATE "+m.table("gateway_state")+" SET platform_initialized=true WHERE id=1"); err != nil {
				return err
			}
		}
		if _, e := tx.Exec(c, "UPDATE "+m.table("gateway_sessions")+" SET revoked=true WHERE user_id=$1 OR ($2 AND user_id IS NULL)", uid, root); e != nil {
			return e
		}
		return audit(c, tx, m.table("gateway_audit"), uid, "user.activate", uid, map[string]any{})
	})
}
func (m *Managed) issue(ctx context.Context, tx pgx.Tx, uid string) (cp.InviteResult, error) {
	out := cp.InviteResult{ID: uid, Token: llm.NewAttemptID() + llm.NewAttemptID()}
	if _, e := tx.Exec(ctx, "DELETE FROM "+m.table("gateway_invitations")+" WHERE user_id=$1", uid); e != nil {
		return cp.InviteResult{}, e
	}
	_, e := tx.Exec(ctx, "INSERT INTO "+m.table("gateway_invitations")+"(digest,user_id,expires_at) VALUES($1,$2,now()+interval '24 hour')", cp.Digest(out.Token), uid)
	return out, e
}
func (m *Managed) Invite(ctx context.Context, s cp.Session, in cp.Invitation) (cp.InviteResult, error) {
	var out cp.InviteResult
	in.Login = strings.ToLower(strings.TrimSpace(in.Login))
	in.Name = strings.TrimSpace(in.Name)
	if !cp.ValidID(in.Login) || len(in.Name) < 1 || len(in.Name) > 150 || in.Platform && in.GroupID != "" {
		return out, llm.Invalid("请输入有效登录名和姓名")
	}
	e := m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		project := ""
		if in.Platform {
			if !s.Platform {
				return denied()
			}
			if s.UserID == "" {
				var exists bool
				if e := tx.QueryRow(c, "SELECT platform_initialized FROM "+m.table("gateway_state")+" WHERE id=1 FOR UPDATE").Scan(&exists); e != nil {
					return e
				}
				if exists {
					return denied()
				}
				if _, e := tx.Exec(c, "DELETE FROM "+m.table("gateway_invitations")+" WHERE user_id IN (SELECT id FROM "+m.table("gateway_users")+" WHERE platform)"); e != nil {
					return e
				}
			}
		} else if e := m.groupAccess(c, tx, s, in.GroupID, &project); e != nil {
			return e
		}
		var existing bool
		out.ID = cp.NewID("u")
		var uid string
		err := tx.QueryRow(c, "INSERT INTO "+m.table("gateway_users")+"(id,login,name,platform) VALUES($1,$2,$3,$4) ON CONFLICT(login) DO NOTHING RETURNING id", out.ID, in.Login, in.Name, in.Platform).Scan(&uid)
		if errors.Is(err, pgx.ErrNoRows) {
			if in.Platform {
				return llm.Failure("conflict", "资源已被其他操作修改或存在冲突", 409)
			}
			if err = tx.QueryRow(c, "SELECT id FROM "+m.table("gateway_users")+" WHERE login=$1 AND enabled AND password_hash IS NOT NULL AND NOT platform FOR UPDATE", in.Login).Scan(&uid); err != nil {
				return llm.Failure("conflict", "资源已被其他操作修改或存在冲突", 409)
			}
			existing = true
		} else if err != nil {
			return err
		}
		if !in.Platform {
			// The user row serializes invitations across projects. Count
			// active memberships even in disabled groups to cover reactivation.
			if existing {
				var full bool
				if err := tx.QueryRow(c, "SELECT EXISTS(SELECT FROM "+m.table("gateway_members")+" WHERE user_id=$1 AND active OFFSET 499)", uid).Scan(&full); err != nil {
					return err
				}
				if full {
					return llm.Failure("membership_limit", "该账号已加入 500 个用户组，请先移出不再使用的组", 409)
				}
			}
			pid := cp.NewID("person")
			if _, e := tx.Exec(c, "INSERT INTO "+m.table("gateway_principals")+"(id,project_id,name,allow_agent) VALUES($1,$2,$3,true)", pid, project, in.Name); e != nil {
				return e
			}
			if _, e := tx.Exec(c, "INSERT INTO "+m.table("gateway_members")+"(principal_id,user_id,group_id) VALUES($1,$2,$3)", pid, uid, in.GroupID); e != nil {
				return e
			}
		}
		out.ID = uid
		if !existing {
			out, err = m.issue(c, tx, uid)
			if err != nil {
				return err
			}
		}
		return m.workspaceAudit(c, tx, s, project, "member.invite", uid)
	})
	if e != nil {
		return cp.InviteResult{}, e
	}
	return out, nil
}
func (m *Managed) groupAccess(c context.Context, tx pgx.Tx, s cp.Session, gid string, project *string) error {
	// Lock the parent before reading its current bindings. SaveGroup holds
	// the same lock when it replaces them, including across a concurrent edit.
	err := tx.QueryRow(c, "SELECT project_id FROM "+m.table("gateway_groups")+" WHERE id=$1 FOR UPDATE", gid).Scan(project)
	if errors.Is(err, pgx.ErrNoRows) {
		return denied()
	}
	if err != nil || s.Platform {
		return err
	}
	access, err := m.access(c, tx, s, *project)
	if err != nil {
		return err
	}
	if !access.can("member.manage") {
		return denied()
	}
	rows, err := tx.Query(c, `SELECT r.id,r.permissions FROM `+m.table("gateway_bindings")+` b
 JOIN `+m.table("gateway_roles")+` r ON r.id=b.role_id
 WHERE b.group_id=$1 ORDER BY r.id FOR SHARE OF r,b`, gid)
	if err != nil {
		return err
	}
	_, err = access.checkAssignments(rows)
	return err
}

// Group edits and membership changes must enforce the same delegation rules.
// Read every permission set under a shared lock until the change commits.
func (a projectAccess) checkAssignments(rows pgx.Rows) (int, error) {
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id string
		var permissions []string
		if err := rows.Scan(&id, &permissions); err != nil {
			return 0, err
		}
		if id == "platform" || id == "tenant" && !a.platform || id == "project" && !a.can("tenant.manage") {
			return 0, denied()
		}
		if id != "developer" && !a.can("role.manage") || !a.canGrant(permissions) {
			return 0, denied()
		}
		count++
	}
	return count, rows.Err()
}

func (m *Managed) UserAction(ctx context.Context, s cp.Session, action string, in cp.WorkspaceAction) (cp.InviteResult, error) {
	out := cp.InviteResult{ID: in.ID}
	e := m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		project := ""
		if action == "remove" {
			if e := m.groupAccess(c, tx, s, in.GroupID, &project); e != nil {
				return e
			}
			if !cp.ValidID(in.PrincipalID) {
				return llm.Invalid("membership principal_id is required")
			}
			var pid string
			if e := tx.QueryRow(c, "UPDATE "+m.table("gateway_members")+" SET active=false WHERE user_id=$1 AND group_id=$2 AND principal_id=$3 AND active RETURNING principal_id", in.ID, in.GroupID, in.PrincipalID).Scan(&pid); e != nil {
				if errors.Is(e, pgx.ErrNoRows) {
					return llm.Failure("conflict", "成员关系已变更，请刷新后重试", 409)
				}
				return e
			}
			if _, e := tx.Exec(c, "UPDATE "+m.table("gateway_keys")+" SET enabled=false, revision=revision+1 WHERE principal_id=$1 AND enabled", pid); e != nil {
				return e
			}
		} else {
			if !s.Platform || s.UserID == "" || s.UserID == in.ID {
				return denied()
			}
			if action != "status" && action != "reset" {
				return llm.Invalid("invalid user action")
			}
			// Lock the actor and the target in stable ID order. Only
			// privileged targets require a write lock on both rows. No
			// global gateway-state lock is needed for user administration.
			var privileged bool
			if err := tx.QueryRow(c, "SELECT platform FROM "+m.table("gateway_users")+" WHERE id=$1", in.ID).Scan(&privileged); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return llm.Failure("conflict", "资源已被其他操作修改或存在冲突", 409)
				}
				return err
			}
			if privileged {
				if _, err := tx.Exec(c, "SELECT id FROM "+m.table("gateway_users")+" WHERE id IN ($1,$2) ORDER BY id FOR UPDATE", s.UserID, in.ID); err != nil {
					return err
				}
			}
			// The target is distinct, so a verified active actor remains.
			var authorized bool
			err := tx.QueryRow(c, "SELECT platform AND enabled AND password_hash IS NOT NULL FROM "+m.table("gateway_users")+" WHERE id=$1 FOR SHARE", s.UserID).Scan(&authorized)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && !authorized {
				return denied()
			}
			if err != nil {
				return err
			}
			tag, e := tx.Exec(c, "UPDATE "+m.table("gateway_users")+" SET enabled=CASE WHEN $3 THEN $4 ELSE enabled END,password_hash=CASE WHEN $5 THEN NULL ELSE password_hash END,revision=revision+1 WHERE id=$1 AND revision=$2", in.ID, in.Revision, action == "status", in.Enabled, action == "reset")
			if e != nil {
				return e
			}
			if tag.RowsAffected() != 1 {
				return llm.Failure("conflict", "资源已被其他操作修改或存在冲突", 409)
			}
			if _, e = tx.Exec(c, "UPDATE "+m.table("gateway_sessions")+" SET revoked=true WHERE user_id=$1", in.ID); e != nil {
				return e
			}
			if action == "reset" {
				out, e = m.issue(c, tx, in.ID)
				if e != nil {
					return e
				}
			}
		}
		return m.workspaceAudit(c, tx, s, project, "user."+action, in.ID)
	})
	if e != nil {
		return cp.InviteResult{}, e
	}
	return out, nil
}

func (m *Managed) SaveRole(ctx context.Context, s cp.Session, v cp.Role) (cp.Role, error) {
	if len(v.Name) < 1 || len(v.Name) > 100 || len(v.Permissions) == 0 || len(v.Permissions) > len(cp.ProjectPermissions) {
		return v, llm.Invalid("请指定角色名称和权限")
	}
	for _, p := range v.Permissions {
		if !slices.Contains(cp.ProjectPermissions, p) {
			return v, denied()
		}
	}
	e := m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		access, err := m.access(c, tx, s, v.ProjectID)
		if err != nil {
			return err
		}
		if !access.can("role.manage") || !access.canGrant(v.Permissions) {
			return denied()
		}
		if v.ID == "" {
			v.ID = cp.NewID("role")
			v.Revision = 1
			if _, e := tx.Exec(c, "INSERT INTO "+m.table("gateway_roles")+"(id,name,permissions,project_id) VALUES($1,$2,$3,$4)", v.ID, v.Name, v.Permissions, v.ProjectID); e != nil {
				return e
			}
		} else {
			tag, e := tx.Exec(c, "UPDATE "+m.table("gateway_roles")+" SET name=$1,permissions=$2,revision=revision+1 WHERE id=$3 AND project_id=$4 AND revision=$5", v.Name, v.Permissions, v.ID, v.ProjectID, v.Revision)
			if e != nil {
				return e
			}
			if tag.RowsAffected() != 1 {
				return llm.Failure("conflict", "资源已被其他操作修改或存在冲突", 409)
			}
			v.Revision++
		}
		return m.workspaceAudit(c, tx, s, v.ProjectID, "role.save", v.ID)
	})
	return v, e
}
func (m *Managed) SaveGroup(ctx context.Context, s cp.Session, v cp.Group) (cp.Group, error) {
	if e := (cp.EntityInput{Name: v.Name, Policy: v.Policy, Models: v.Models, Providers: v.Providers}).Validate(); e != nil {
		return v, e
	}
	if len(v.Roles) < 1 || len(v.Roles) > 32 {
		return v, llm.Invalid("请选择 1 至 32 个角色")
	}
	data, _ := json.Marshal(v.Policy)
	e := m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
		access, err := m.access(c, tx, s, v.ProjectID)
		if err != nil {
			return err
		}
		if !access.can("group.manage") || !access.can("role.manage") || !access.can("budget.manage") {
			return denied()
		}
		tenant := access.can("tenant.manage")
		rows, err := tx.Query(c, `SELECT id,permissions FROM `+m.table("gateway_roles")+`
 WHERE id=ANY($1) AND (project_id IS NULL OR project_id=$2) ORDER BY id FOR SHARE`, v.Roles, v.ProjectID)
		if err != nil {
			return err
		}
		count, err := access.checkAssignments(rows)
		if err != nil {
			return err
		}
		if count != len(v.Roles) {
			return denied()
		}
		if v.ID == "" {
			v.ID = cp.NewID("group")
			v.Revision = 1
			if _, e := tx.Exec(c, "INSERT INTO "+m.table("gateway_groups")+"(id,project_id,name,models,providers,policy,enabled,allow_agent) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", v.ID, v.ProjectID, v.Name, v.Models, v.Providers, data, v.Enabled, v.AllowAgent); e != nil {
				return e
			}
		} else {
			tag, e := tx.Exec(c, `UPDATE `+m.table("gateway_groups")+` g SET name=$3,models=$4,providers=$5,policy=$6,enabled=$7,allow_agent=$8,revision=revision+1 WHERE id=$1 AND project_id=$2 AND revision=$9 AND NOT EXISTS(SELECT FROM `+m.table("gateway_bindings")+` WHERE group_id=g.id AND ((role_id='tenant' AND NOT $10) OR (role_id='project' AND NOT $11)))`, v.ID, v.ProjectID, v.Name, v.Models, v.Providers, data, v.Enabled, v.AllowAgent, v.Revision, s.Platform, tenant)
			if e != nil {
				return e
			}
			if tag.RowsAffected() != 1 {
				return llm.Failure("conflict", "资源已被其他操作修改或存在冲突", 409)
			}
			v.Revision++
			if _, e = tx.Exec(c, "DELETE FROM "+m.table("gateway_bindings")+" WHERE group_id=$1", v.ID); e != nil {
				return e
			}
		}
		if _, e := tx.Exec(c, "INSERT INTO "+m.table("gateway_bindings")+" SELECT $1,unnest($2::text[])", v.ID, v.Roles); e != nil {
			return e
		}
		return m.workspaceAudit(c, tx, s, v.ProjectID, "group.save", v.ID)
	})
	return v, e
}
func (m *Managed) PersonalKey(ctx context.Context, s cp.Session, in cp.PersonalKey) (cp.KeyCreated, error) {
	var out cp.KeyCreated
	for _, g := range s.Grants {
		if g.GroupID != in.GroupID || !slices.Contains(g.Permissions, "key.manage") || !slices.Contains(g.Permissions, "inference.use") {
			continue
		}
		e := m.tx(ctx, func(c context.Context, tx pgx.Tx) error {
			var ok bool
			if e := tx.QueryRow(c, "SELECT active FROM "+m.table("gateway_members")+" WHERE principal_id=$1 AND user_id=$2 FOR SHARE", g.PrincipalID, s.UserID).Scan(&ok); e != nil || !ok {
				return denied()
			}
			expiry := time.Now().Add(90 * 24 * time.Hour)
			var e error
			out, e = m.insertKey(c, tx, cp.KeyInput{Name: in.Name, PrincipalID: g.PrincipalID, ExpiresAt: &expiry})
			if e != nil {
				return e
			}
			if _, e = m.identity(c, tx, out.Key.ID, true, true); e != nil {
				return e
			}
			return m.workspaceAudit(c, tx, s, g.ProjectID, "key.issue", out.Key.ID)
		})
		if e != nil {
			return cp.KeyCreated{}, e
		}
		return out, nil
	}
	return out, denied()
}
func (m *Managed) RevokePersonal(ctx context.Context, s cp.Session, in cp.WorkspaceAction) error {
	k, e := m.Key(ctx, in.ID)
	if e != nil {
		return denied()
	}
	for _, g := range s.Grants {
		if g.PrincipalID == k.PrincipalID {
			return m.RevokeKey(ctx, in.ID, in.Revision, s.UserID)
		}
	}
	return denied()
}

func pageOf[T any](rows pgx.Rows, err error, id func(T) string) (any, error) {
	if err != nil {
		return nil, managedErr(err)
	}
	data, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil {
		return nil, managedErr(err)
	}
	return workspacePage(data, id), nil
}
func workspacePage[T any](data []T, id func(T) string) cp.Page[T] {
	p := cp.Page[T]{Data: data}
	if len(data) > 100 {
		p.Data = data[:100]
		p.NextCursor = id(data[99])
	}
	return p
}
func (m *Managed) Directory(ctx context.Context, s cp.Session, path, project, group, cursor, search string) (any, error) {
	if len(search) > 128 || len(cursor) > 128 {
		return nil, llm.Invalid("invalid filters")
	}
	access, err := m.access(ctx, m.db, s, project)
	if err != nil {
		return nil, err
	}
	switch path {
	case "me/projects":
		data, e := m.projects(ctx, s, cursor)
		return workspacePage(data, func(v cp.ProjectView) string { return v.ID }), managedErr(e)
	case "users":
		if !access.can("member.manage") {
			return nil, denied()
		}
		prefix := strings.ToLower(search)
		if s.Platform && project == "" && group == "" {
			rows, e := m.db.Query(ctx, `SELECT u.id,u.login,u.name,u.enabled,u.password_hash IS NULL,u.platform,u.revision,''
 FROM `+m.table("gateway_users")+` u
 WHERE u.id>$1 AND starts_with(u.login,$2) ORDER BY u.id LIMIT 101`, cursor, prefix)
			return pageOf(rows, e, func(v cp.Member) string { return v.ID })
		}
		if group != "" {
			rows, e := m.db.Query(ctx, `SELECT u.id,u.login,u.name,u.enabled,u.password_hash IS NULL,u.platform,u.revision,b.principal_id
 FROM `+m.table("gateway_members")+` b
 JOIN `+m.table("gateway_groups")+` g ON g.id=b.group_id AND g.project_id=$3
 JOIN `+m.table("gateway_users")+` u ON u.id=b.user_id
 WHERE b.group_id=$4 AND b.active AND u.id>$1 AND starts_with(u.login,$2)
 ORDER BY u.id LIMIT 101`, cursor, prefix, project, group)
			return pageOf(rows, e, func(v cp.Member) string { return v.ID })
		}
		rows, e := m.db.Query(ctx, `SELECT DISTINCT ON (u.id) u.id,u.login,u.name,u.enabled,u.password_hash IS NULL,u.platform,u.revision,''
 FROM `+m.table("gateway_groups")+` g
 JOIN `+m.table("gateway_members")+` b ON b.group_id=g.id AND b.active
 JOIN `+m.table("gateway_users")+` u ON u.id=b.user_id
 WHERE g.project_id=$3 AND u.id>$1 AND starts_with(u.login,$2)
 ORDER BY u.id LIMIT 101`, cursor, prefix, project)
		return pageOf(rows, e, func(v cp.Member) string { return v.ID })
	case "groups", "roles":
		if !access.can("group.manage") && !access.can("member.manage") && !access.can("role.manage") && !access.can("budget.manage") {
			return nil, denied()
		}
		if path == "roles" {
			rows, e := m.db.Query(ctx, "SELECT id,coalesce(project_id,''),name,permissions,revision FROM "+m.table("gateway_roles")+" WHERE id>$1 AND id<>'platform' AND (project_id IS NULL OR project_id=$2) ORDER BY id LIMIT 101", cursor, project)
			return pageOf(rows, e, func(v cp.Role) string { return v.ID })
		}
		rows, e := m.db.Query(ctx, `SELECT id,project_id,name,models,providers,ARRAY(SELECT role_id FROM `+m.table("gateway_bindings")+` WHERE group_id=g.id ORDER BY role_id),policy,enabled,allow_agent,revision FROM `+m.table("gateway_groups")+` g WHERE project_id=$1 AND id>$2 ORDER BY id LIMIT 101`, project, cursor)
		return pageOf(rows, e, func(v cp.Group) string { return v.ID })
	case "me/keys":
		var pids []string
		for _, g := range s.Grants {
			if g.ProjectID == project {
				pids = append(pids, g.PrincipalID)
			}
		}
		rows, e := m.db.Query(ctx, "SELECT "+keyColumns+" FROM "+m.table("gateway_keys")+" WHERE principal_id=ANY($1) AND id>$2 ORDER BY id LIMIT 101", pids, cursor)
		if e != nil {
			return nil, managedErr(e)
		}
		defer rows.Close()
		keys := []cp.KeyInfo{}
		for rows.Next() {
			k, e := scanKey(rows)
			if e != nil {
				return nil, managedErr(e)
			}
			keys = append(keys, k)
		}
		return workspacePage(keys, func(v cp.KeyInfo) string { return v.ID }), managedErr(rows.Err())
	case "me/audit":
		if !access.can("audit.read") {
			return nil, denied()
		}
		return m.AuditEvents(ctx, cp.Query{ProjectID: project, Limit: 100, Cursor: cursor, From: time.Now().Add(-30 * 24 * time.Hour), To: time.Now()})
	}
	return nil, denied()
}
