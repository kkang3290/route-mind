//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestWorkspaceBoundary(t *testing.T) {
	ctx := context.Background()
	m, _, _, _ := managedFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	epoch := cp.Digest("admin")
	old, root, e := m.LoginSession(ctx, epoch, time.Hour, time.Minute, "", "")
	must(e)
	enter := func(login, code string) cp.Session {
		password := "test password long enough"
		must(m.Activate(ctx, code, password))
		if m.Activate(ctx, code, password) == nil {
			t.Fatal("activation code replay")
		}
		uid, hash, e := m.VerifyPassword(ctx, login, password)
		must(e)
		token, _, e := m.LoginSession(ctx, epoch, time.Hour, time.Minute, uid, hash)
		must(e)
		s, e := m.Session(ctx, token, epoch, "", time.Minute)
		must(e)
		return s
	}
	inv, e := m.Invite(ctx, root, cp.Invitation{Login: "root", Name: "Root", Platform: true})
	must(e)
	root = enter("root", inv.Token)
	if _, e = m.Session(ctx, old, epoch, "", time.Minute); e == nil {
		t.Fatal("legacy session survived activation")
	}
	create := func(name string) cp.Group {
		g, e := m.SaveGroup(ctx, root, cp.Group{ProjectID: "default", Name: name, Enabled: true, Roles: []string{"developer"}, Models: []string{"small"}, Providers: []string{"p"}})
		must(e)
		return g
	}
	a, b := create("a"), create("b")
	invite := cp.Invitation{Login: "member", Name: "One", GroupID: a.ID}
	inv, e = m.Invite(ctx, root, invite)
	must(e)
	s := enter("member", inv.Token)
	invite.GroupID = b.ID
	next, e := m.Invite(ctx, root, invite)
	must(e)
	if next.Token != "" {
		t.Fatal("existing login must not issue reset token")
	}
	login := func() cp.Session {
		uid, hash, e := m.VerifyPassword(ctx, "member", "test password long enough")
		must(e)
		_, v, e := m.LoginSession(ctx, epoch, time.Hour, time.Minute, uid, hash)
		must(e)
		return v
	}
	s = login()
	if s.Platform || len(s.Grants) != 2 {
		t.Fatalf("grants %v", s.Grants)
	}
	if _, e = m.Directory(ctx, s, "users", "default", "", "", ""); e == nil {
		t.Fatal("reader gained directory access")
	}
	if _, e = m.SaveGroup(ctx, s, a); e == nil {
		t.Fatal("self elevation")
	}
	issue := func(g string) cp.KeyCreated {
		k, e := m.PersonalKey(ctx, s, cp.PersonalKey{GroupID: g, Name: "mine"})
		must(e)
		return k
	}
	ka, kb := issue(a.ID), issue(b.ID)
	x, e := m.Authenticate(ctx, ka.Secret)
	must(e)
	y, e := m.Authenticate(ctx, kb.Secret)
	must(e)
	if x.Metadata.PrincipalID == y.Metadata.PrincipalID || x.Scopes[0].ID != a.ID {
		t.Fatal("group isolation")
	}
	_, e = m.UserAction(ctx, root, "remove", cp.WorkspaceAction{ID: s.UserID, GroupID: a.ID, PrincipalID: x.Metadata.PrincipalID})
	must(e)
	if _, e = m.Authenticate(ctx, ka.Secret); e == nil {
		t.Fatal("revocation failed")
	}
	_, e = m.Authenticate(ctx, kb.Secret)
	must(e)
	invite.GroupID = a.ID
	_, e = m.Invite(ctx, root, invite)
	must(e)
	if _, e = m.Authenticate(ctx, ka.Secret); e == nil {
		t.Fatal("key resurrected")
	}
	if _, _, err := m.LoginSession(ctx, epoch, time.Hour, time.Minute, "", ""); err == nil {
		t.Fatal("bootstrap credential still accepted")
	}
	restricted, e := m.SaveRole(ctx, root, cp.Role{ProjectID: "default", Name: "restricted", Permissions: []string{"analytics.read"}})
	must(e)
	finance, e := m.SaveGroup(ctx, root, cp.Group{ProjectID: "default", Name: "restricted", Enabled: true, Roles: []string{restricted.ID}})
	must(e)
	manager := cp.Session{UserID: s.UserID, Grants: []cp.Grant{{ProjectID: "default", Permissions: []string{"member.manage", "role.manage"}}}}
	if _, err := m.Invite(ctx, manager, cp.Invitation{GroupID: finance.ID, Login: "member", Name: "One"}); err == nil {
		t.Fatal("manager assigned additional permissions to self")
	}
	if _, err := m.Directory(ctx, manager, "users", "other-project", "", "", ""); err == nil || llm.AsError(err).Status != 403 {
		t.Fatal("cross-project access")
	}
	if _, err := m.SaveRole(ctx, manager, restricted); err == nil {
		t.Fatal("manager assigned unauthorized role permissions")
	}
	reset, e := m.UserAction(ctx, root, "reset", cp.WorkspaceAction{ID: s.UserID, Revision: 2})
	must(e)
	if _, _, err := m.VerifyPassword(ctx, "member", "test password long enough"); err == nil {
		t.Fatal("old password accepted during reset")
	}
	if _, err := m.Authenticate(ctx, kb.Secret); err == nil {
		t.Fatal("inference during reset")
	}
	must(m.Activate(ctx, reset.Token, "new test password long enough"))
	_, _, e = m.VerifyPassword(ctx, "member", "new test password long enough")
	must(e)
	for _, path := range []string{"me/projects", "users", "roles", "groups", "me/keys", "me/audit"} {
		_, e = m.Directory(ctx, root, path, "default", "", "", "")
		must(e)
	}
}

func TestRoleAssignmentScopeMatchesMembership(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	root := cp.Session{Platform: true}
	admin := func(permissions ...string) cp.Session {
		return cp.Session{UserID: "manager", Grants: []cp.Grant{{TenantID: "default", ProjectID: "default", Permissions: permissions}}}
	}
	project := admin(cp.ProjectPermissions...)
	tenant := admin("tenant.manage")
	member := admin("member.manage", "key.manage", "inference.use", "analytics.read")
	for _, tc := range []struct {
		name               string
		actor              cp.Session
		roles              []string
		canSave, canInvite bool
	}{
		{"tenant-assigns-project", tenant, []string{"project", "developer"}, true, true},
		{"tenant-cannot-assign-tenant", tenant, []string{"developer", "tenant"}, false, false},
		{"project-cannot-assign-project", project, []string{"developer", "project"}, false, false},
		{"project-assigns-finance", project, []string{"developer", "finance"}, true, true},
		{"member-assigns-developer", member, []string{"developer"}, false, true},
		{"member-needs-role-management", member, []string{"developer", "finance"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, e := m.SaveGroup(ctx, root, cp.Group{Name: tc.name, ProjectID: "default", Roles: tc.roles, Enabled: true})
			requireNoError(t, e)
			_, e = m.SaveGroup(ctx, tc.actor, g)
			if (e == nil) != tc.canSave || e != nil && llm.AsError(e).Status != 403 {
				t.Fatalf("save group: %v", e)
			}
			_, e = m.Invite(ctx, tc.actor, cp.Invitation{GroupID: g.ID, Name: "Test", Login: tc.name})
			if (e == nil) != tc.canInvite || e != nil && llm.AsError(e).Status != 403 {
				t.Fatalf("invite: %v", e)
			}
		})
	}
}
