//go:build helm

package app

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kkang3290/route-mind/internal/config"
	"gopkg.in/yaml.v3"
)

// Render the production values and run the same strict validation as serve.
// No Kubernetes connection or provider credentials are needed.
func TestHelmRoleConfigs(t *testing.T) {
	helm := os.Getenv("HELM")
	if helm == "" {
		helm = "helm"
	}
	manifest, err := exec.Command(helm, "template", "rm", "../../deploy/helm/route-mind", "--set", "ingress.enabled=true", "--set", "trustedProxyCIDRs={10.0.0.0/8}", "--set", "customMetrics=true", "--set", "partitions.enabled=true", "--set", "networkPolicy.enabled=true").Output()
	if err != nil {
		t.Fatal(err)
	}
	baseEnv := map[string]string{"APP_ENV": "production", "REDIS_URL": "rediss://user:fixture@cache.example:6379/0", "DATABASE_URL": "postgres://app:fixture@db.example/rm?sslmode=verify-full"}
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	seen := map[string]bool{}
	var epoch string
	for {
		var doc struct {
			Kind string
			Data map[string]string
		}
		err = decoder.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if doc.Kind != "ConfigMap" {
			continue
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err = os.WriteFile(path, []byte(doc.Data["config.yaml"]), 0600); err != nil {
			t.Fatal(err)
		}
		roleEnv := map[string]string{}
		for k, v := range baseEnv {
			roleEnv[k] = v
		}
		// Prove each role only requires its own secrets: admin/worker must not require OPENAI_API_KEY,
		// and inference/worker must not require ROUTE_MIND_ADMIN_KEY.
		if strings.Contains(doc.Data["config.yaml"], "role: inference") {
			roleEnv["OPENAI_API_KEY"] = "fixture-only"
		}
		if strings.Contains(doc.Data["config.yaml"], "role: admin") {
			roleEnv["ROUTE_MIND_ADMIN_KEY"] = strings.Repeat("z", 48)
		}
		runtime, e := config.LoadServing(path, func(k string) string { return roleEnv[k] })
		if e != nil {
			t.Fatal(e)
		}
		role := runtime.Config.App.Role
		_, spec := bootstrapManifest(runtime)
		if epoch != "" && spec.ResourceEpoch != epoch {
			t.Fatal("roles disagree on infrastructure")
		}
		epoch = spec.ResourceEpoch
		if runtime.Config.Admin.Enabled != (role == "admin") {
			t.Fatal("unexpected console exposure")
		}
		seen[role] = true
	}
	if !seen["admin"] || !seen["inference"] || !seen["worker"] {
		t.Fatal(seen)
	}
}
