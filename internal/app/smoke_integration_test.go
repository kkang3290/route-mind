//go:build integration && smoke

package app_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/kkang3290/route-mind/internal/migration"
	"github.com/kkang3290/route-mind/internal/testutil"
)

// The Go fixture owns the database schema and its cleanup. Python owns only the
// subprocesses and Redis namespaces it creates; neither script touches public.
func TestBinarySmoke(t *testing.T) { binarySmoke(t, "smoke.py", "") }
func TestCoordinationBinarySmoke(t *testing.T) {
	for _, phase := range []string{"rate", "capacity", "breaker", "crash", "outage"} {
		t.Run(phase, func(t *testing.T) { binarySmoke(t, "smoke_coordination.py", phase) })
	}
}
func binarySmoke(t *testing.T, script, phase string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dsn, _, schema := testutil.Database(t)
	runner, err := migration.Open(ctx, dsn, migration.Options{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if err = runner.Up(ctx); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, "python3", "-I", filepath.Join(root, "scripts", script))
	command.Dir = root
	command.Env = append(os.Environ(), "RM_SMOKE_SCHEMA="+schema, "RM_SMOKE_PHASE="+phase, "TEST_DATABASE_URL="+dsn)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("real binary smoke: %v\n%s", err, output)
	}
	t.Log(string(output))
}
