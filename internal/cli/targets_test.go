package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/cli"
	"github.com/rbalukja15/k8s-doctor/internal/targets"
)

const gitopsRoot = "../../fixtures/e2e/gitops"

func TestTargetsCommand(t *testing.T) {
	code, out, errOut := run("targets", "--root", gitopsRoot)
	if code != cli.ExitOK {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	for _, s := range []string{"PATH", "deployables/webshop/overlays/staging  ", "argocd", "webshop-prod-acme"} {
		if !strings.Contains(out, s) {
			t.Errorf("output is missing %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "Skipped:") {
		t.Errorf("nothing should be skipped:\n%s", out)
	}

	code, out, _ = run("targets", "--root", gitopsRoot, "--targets", "deployables/*/overlays/prod/tenant/*", "--format", "json")
	var res targets.Result
	if code != cli.ExitOK || json.Unmarshal([]byte(out), &res) != nil || len(res.Targets) != 3 {
		t.Fatalf("filtered json: code %d, %s", code, out)
	}
}

func TestTargetsSkippedAndEmpty(t *testing.T) {
	root := t.TempDir()
	app := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: cache}\nspec:\n  source: {repoURL: https://charts.example.com, chart: redis}\n"
	if err := os.WriteFile(filepath.Join(root, "app.yaml"), []byte(app), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run("targets", "--root", root)
	if code != cli.ExitOK || !strings.Contains(out, "No targets found.") || !strings.Contains(out, "cache redis (app.yaml): Helm chart from a chart repository") {
		t.Errorf("code %d:\n%s", code, out)
	}
}

func TestTargetsErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"targets"}, cli.ExitUsage, "--root is required"},
		{[]string{"targets", "--root", gitopsRoot, "--format", "html"}, cli.ExitUsage, "--format must be"},
		{[]string{"targets", "--root", gitopsRoot, "--targets", "[a-"}, cli.ExitUsage, "bad --targets pattern"},
		{[]string{"targets", "--root", gitopsRoot, "extra"}, cli.ExitUsage, "unexpected argument"},
		{[]string{"targets", "--root", "/does/not/exist"}, cli.ExitError, "no such file"},
	} {
		code, _, errOut := run(tc.args...)
		if code != tc.code || !strings.Contains(errOut, tc.msg) {
			t.Errorf("%v: code %d, stderr %q", tc.args, code, errOut)
		}
	}
}

func TestTargetsUnreadableFileLabel(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(filepath.Join(root, "missing.yaml"), filepath.Join(root, "bad.yaml")); err != nil {
		t.Skip("symlinks not supported:", err)
	}
	_, out, _ := run("targets", "--root", root)
	if !strings.Contains(out, "  bad.yaml: unreadable") || strings.Contains(out, "(unnamed)") {
		t.Errorf("output:\n%s", out)
	}
}
