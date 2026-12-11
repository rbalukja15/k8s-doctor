package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/rbalukja15/k8s-doctor/internal/cli"
	"github.com/rbalukja15/k8s-doctor/internal/report"
)

func validateV2(t *testing.T, raw []byte) {
	t.Helper()
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(report.SchemaV2))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource("report.v2.json", schemaDoc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile("report.v2.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Errorf("report does not match the v2 schema: %v", err)
	}
}

// TestCheckRootGitOps is the #41 acceptance check: a run over the GitOps
// fixture gives a v2 report with one entry per target that validates
// against the schema. The initech tenant needs LoadRestrictionsNone, so it
// fails to build while every other target is still checked.
func TestCheckRootGitOps(t *testing.T) {
	reportFile := filepath.Join(t.TempDir(), "report.json")
	code, out, errOut := run("check", "--root", gitopsRoot, "--format", "json", "--report", reportFile)
	if code != cli.ExitOK {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	validateV2(t, []byte(out))
	file, err := os.ReadFile(reportFile)
	if err != nil || !bytes.Equal(file, []byte(out)) {
		t.Errorf("--report file differs from stdout (%v)", err)
	}
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if r.SchemaVersion != "v2" || len(r.Targets) != 4 {
		t.Fatalf("version %s, %d targets", r.SchemaVersion, len(r.Targets))
	}
	for _, tr := range r.Targets {
		want := report.TargetOK
		if strings.HasSuffix(tr.Path, "/initech") {
			want = report.TargetBuildFailed
			if !strings.Contains(tr.Error, "is not in or below") {
				t.Errorf("initech error %q", tr.Error)
			}
		}
		if tr.Status != want || tr.Source != "argocd" || len(tr.Applications) != 1 {
			t.Errorf("target %s: %+v", tr.Path, tr)
		}
	}

	code, _, errOut = run("check", "--root", gitopsRoot, "--fail-on-build-error")
	if code != cli.ExitError || !strings.Contains(errOut, "1 target failed to build") {
		t.Errorf("--fail-on-build-error: code %d, stderr %q", code, errOut)
	}
	code, out, _ = run("check", "--root", gitopsRoot, "--targets", "deployables/*/overlays/staging", "--format", "json", "--fail-on-build-error")
	if code != cli.ExitOK || strings.Count(out, `"path"`) != 1 || !strings.Contains(out, `"filter": "deployables/*/overlays/staging"`) {
		t.Errorf("--targets: code %d\n%s", code, out)
	}
}

// writeRepo writes a small GitOps repo: a base with a mutable image and two
// tenant overlays, so both tenants have the same findings.
func writeRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"web/base/kustomization.yaml": "resources: [deployment.yaml]\n",
		"web/base/deployment.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  replicas: 1
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
        - name: app
          image: registry.example.com/web:latest
`,
		"web/tenant/acme/kustomization.yaml":   "namespace: web-acme\nresources: [../../base]\n",
		"web/tenant/globex/kustomization.yaml": "namespace: web-acme\nresources: [../../base]\n",
		"web/tenant/broken/kustomization.yaml": "resources: [../../base, missing.yaml]\n",
	}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestCheckRootFindings checks findings are reported per target, and that
// the same finding in two tenants (here even in the same namespace) gets
// two IDs.
func TestCheckRootFindings(t *testing.T) {
	root := writeRepo(t)
	code, out, errOut := run("check", "--root", root, "--format", "json", "--fail-on", "low")
	if code < cli.ExitFindingLow {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	validateV2(t, []byte(out))
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	byPath := map[string]report.TargetResult{}
	for _, tr := range r.Targets {
		byPath[tr.Path] = tr
		if tr.Source != "leaf" {
			t.Errorf("%s: source %s", tr.Path, tr.Source)
		}
	}
	acme, globex, broken := byPath["web/tenant/acme"], byPath["web/tenant/globex"], byPath["web/tenant/broken"]
	if len(r.Targets) != 3 || broken.Status != report.TargetBuildFailed || len(acme.Findings) == 0 || len(acme.Findings) != len(globex.Findings) {
		t.Fatalf("targets %+v", r.Targets)
	}
	ids := map[string]bool{}
	for _, f := range append(acme.Findings, globex.Findings...) {
		if ids[f.ID] {
			t.Errorf("finding ID %s appears in both tenants", f.ID)
		}
		ids[f.ID] = true
	}
	if r.Summary.Total != 2*len(acme.Findings) {
		t.Errorf("total %d", r.Summary.Total)
	}

	code, out, _ = run("check", "--root", root, "--color", "never")
	for _, s := range []string{"== web/tenant/acme\n", "== web/tenant/globex\n", "build-failed  web/tenant/broken", "3 targets · 1 build failed · "} {
		if !strings.Contains(out, s) {
			t.Errorf("text (code %d) is missing %q:\n%s", code, s, out)
		}
	}
}

func TestCheckRootFlagErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"check", "--root", gitopsRoot, "--manifests", gitopsRoot}, "cannot be combined"},
		{[]string{"check", "--root", gitopsRoot, "--format", "html"}, "html is single-input"},
		{[]string{"check", "--root", gitopsRoot, "--patches"}, "--patches is not supported with --root"},
		{[]string{"check", "--root", gitopsRoot, "--targets", "[a-"}, "bad --targets pattern"},
		{[]string{"check", "--manifests", gitopsRoot, "--targets", "x"}, "need --root"},
		{[]string{"check", "--snapshot", clean, "--fail-on-build-error"}, "need --root"},
	} {
		code, _, errOut := run(tc.args...)
		if code != cli.ExitUsage || !strings.Contains(errOut, tc.msg) {
			t.Errorf("%v: code %d, stderr %q", tc.args, code, errOut)
		}
	}
	if code, _, _ := run("check", "--root", "/does/not/exist"); code != cli.ExitError {
		t.Errorf("missing root: code %d", code)
	}
}

func TestSchemaCommandVersions(t *testing.T) {
	if code, out, _ := run("schema", "v2"); code != cli.ExitOK || !strings.Contains(out, `"const": "v2"`) {
		t.Errorf("schema v2: code %d", code)
	}
	if code, out, _ := run("schema", "v1"); code != cli.ExitOK || !strings.Contains(out, `"const": "v1"`) {
		t.Errorf("schema v1: code %d", code)
	}
	if code, _, _ := run("schema", "v3"); code != cli.ExitUsage {
		t.Errorf("schema v3: code %d", code)
	}
}
