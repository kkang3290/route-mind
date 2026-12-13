//go:build integration

package postgres_test

import (
	"context"
	cp "github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"strings"
	"testing"
	"time"
)

func TestManagedSessionsAreDigestOnlyAndBoundToCredentialEpoch(t *testing.T) {
	m, _, pool, schema := managedFixture(t)
	ctx := context.Background()
	epoch := cp.Digest("admin credential")
	token, s, e := m.LoginSession(ctx, epoch, 8*time.Hour, 30*time.Minute, "", "")
	if e != nil {
		t.Fatal(e)
	}
	if len(token) < 64 || s.CSRFToken == "" {
		t.Fatal("missing opaque session/CSRF secret")
	}
	loaded, e := m.Session(ctx, token, epoch, "", 30*time.Minute)
	if e != nil || loaded.ID != s.ID || loaded.CSRFToken != s.CSRFToken {
		t.Fatalf("session reload: %+v %v", loaded, e)
	}
	if _, e = m.Session(ctx, token, epoch, "bad", 30*time.Minute); e == nil || llm.AsError(e).Status != 403 {
		t.Fatalf("bad CSRF accepted: %v", e)
	}
	if _, e = m.Session(ctx, token, cp.Digest("rotated"), "", 30*time.Minute); e == nil {
		t.Fatal("old admin credential epoch remained valid")
	}
	var row string
	if e = pool.QueryRow(ctx, "SELECT row_to_json(s)::text FROM "+schema+".gateway_sessions s WHERE id=$1", s.ID).Scan(&row); e != nil {
		t.Fatal(e)
	}
	if strings.Contains(row, token) || strings.Contains(row, s.CSRFToken) {
		t.Fatal("plaintext session or CSRF token persisted")
	}
	if e = m.RevokeSession(ctx, token, epoch); e != nil {
		t.Fatal(e)
	}
	if _, e = m.Session(ctx, token, epoch, "", 30*time.Minute); e == nil {
		t.Fatal("logout did not revoke session")
	}
}
func TestManagedLoginThrottleIsSharedAndSurvivesDenials(t *testing.T) {
	m, _ := managed(t)
	ctx := context.Background()
	for range 10 {
		if e := m.LoginFailures(ctx, cp.Digest("client"), 10, true); e != nil {
			t.Fatal(e)
		}
	}
	for range 2 {
		if e := m.LoginFailures(ctx, cp.Digest("client"), 10, true); e == nil || llm.AsError(e).Status != 429 {
			t.Fatalf("login throttle reset on denial: %v", e)
		}
	}
	if e := m.LoginFailures(ctx, cp.Digest("other-client"), 10, true); e != nil {
		t.Fatalf("per-address limiter merged independent clients: %v", e)
	}
}
