package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInspectedValuesStayOut: with inspect keys configured, the values are
// collected for rules, but no report format and not the snapshot command
// prints them.
func TestInspectedValuesStayOut(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "k8s-doctor.yaml")
	if err := os.WriteFile(cfg, []byte("inspect:\n  configMapKeys: [\"*_URL\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	acme := gitopsRoot + "/deployables/webshop/overlays/prod/tenant/acme"
	report := filepath.Join(t.TempDir(), "report.html")
	runs := map[string][]string{
		"text": {"check", "--manifests", acme, "--config", cfg, "--color", "never"},
		"json": {"check", "--manifests", acme, "--config", cfg, "--format", "json"},
		"html": {"check", "--manifests", acme, "--config", cfg, "--format", "html", "--report", report},
		"root": {"check", "--root", gitopsRoot, "--config", cfg, "--format", "json"},
		"snap": {"snapshot", "--manifests", acme},
	}
	for name, args := range runs {
		_, out, errOut := run(args...)
		if name == "html" {
			b, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			out = string(b)
		}
		for _, v := range []string{"catalog:8080", "postgres://", "${CATALOG_SERVICE_URL}"} {
			if strings.Contains(out, v) || strings.Contains(errOut, v) {
				t.Errorf("%s: output contains %q", name, v)
			}
		}
	}
}
