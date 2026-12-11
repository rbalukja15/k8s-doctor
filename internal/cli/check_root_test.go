package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	validateV2(t, []byte(out))
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	// The broken tenant does not change the code without
	// --fail-on-build-error; with it, the build failure wins over findings.
	worst, ok := r.WorstSeverity()
	if !ok || code != cli.ExitCodeFor(worst) {
		t.Fatalf("code %d, worst %v, stderr %q", code, worst, errOut)
	}
	if code, _, _ := run("check", "--root", root, "--fail-on", "low", "--fail-on-build-error"); code != cli.ExitError {
		t.Errorf("--fail-on-build-error with findings: code %d", code)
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

// TestLoadRestrictor is the #39 acceptance check: the overlay that needs
// LoadRestrictionsNone fails by default (TestCheckRootGitOps) and builds
// with the flag or with a config entry for its path.
func TestLoadRestrictor(t *testing.T) {
	code, out, errOut := run("check", "--root", gitopsRoot, "--load-restrictor", "none", "--fail-on-build-error", "--color", "never")
	if code != cli.ExitOK || strings.Contains(out, "build-failed") {
		t.Errorf("--load-restrictor none: code %d, stderr %q\n%s", code, errOut, out)
	}

	cfg := filepath.Join(t.TempDir(), "k8s-doctor.yaml")
	if err := os.WriteFile(cfg, []byte("kustomize:\n  loadRestrictor:\n    - path: deployables/*/overlays/prod/tenant/initech\n      value: none\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("check", "--root", gitopsRoot, "--config", cfg, "--fail-on-build-error", "--color", "never")
	if code != cli.ExitOK || strings.Contains(out, "build-failed") {
		t.Errorf("config entry: code %d, stderr %q\n%s", code, errOut, out)
	}

	// A config entry beats the flag for its path only: with the flag at
	// none and initech pinned to rootOnly, initech alone fails.
	if err := os.WriteFile(cfg, []byte("kustomize:\n  loadRestrictor:\n    - path: deployables/*/overlays/prod/tenant/initech\n      value: rootOnly\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("check", "--root", gitopsRoot, "--config", cfg, "--load-restrictor", "none", "--fail-on-build-error", "--color", "never")
	if code != cli.ExitError || strings.Count(out, "build-failed") != 1 || !strings.Contains(out, "initech") {
		t.Errorf("config rootOnly over flag none: code %d, stderr %q\n%s", code, errOut, out)
	}

	initech := gitopsRoot + "/deployables/webshop/overlays/prod/tenant/initech"
	if code, _, errOut := run("check", "--manifests", initech, "--load-restrictor", "LoadRestrictionsNone"); code != cli.ExitOK {
		t.Errorf("--manifests: code %d, stderr %q", code, errOut)
	}
	if code, _, errOut := run("drift", "--base", gitopsRoot+"/deployables/webshop/overlays/prod/tenant/acme", "--target", initech, "--load-restrictor", "none"); code == cli.ExitError || code == cli.ExitUsage {
		t.Errorf("drift: code %d, stderr %q", code, errOut)
	}
	if code, _, _ := run("drift", "--base", gitopsRoot+"/deployables/webshop/overlays/prod/tenant/acme", "--target", initech); code != cli.ExitError {
		t.Errorf("drift without --load-restrictor should fail to build initech: code %d", code)
	}
	for _, args := range [][]string{
		{"check", "--root", gitopsRoot, "--load-restrictor", "sometimes"},
		{"check", "--manifests", initech, "--load-restrictor", "sometimes"},
		{"check", "--snapshot", clean, "--load-restrictor", "none"},
		{"drift", "--base", initech, "--target", initech + "/..", "--load-restrictor", "x"},
	} {
		if code, _, errOut := run(args...); code != cli.ExitUsage || !strings.Contains(errOut, "load-restrictor") {
			t.Errorf("%v: code %d, stderr %q", args, code, errOut)
		}
	}
}

// TestCausedBy: check --root names the broken tenant on a parent overlay
// that fails because of it.
func TestCausedBy(t *testing.T) {
	root := writeRepo(t)
	all := filepath.Join(root, "web", "all")
	if err := os.MkdirAll(all, 0o755); err != nil {
		t.Fatal(err)
	}
	// acme and globex share a namespace, so give the parent only acme and
	// the broken tenant.
	if err := os.WriteFile(filepath.Join(all, "kustomization.yaml"), []byte("resources: [../tenant/acme, ../tenant/broken]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run("check", "--root", root, "--targets", "web/all", "--format", "json")
	if code == cli.ExitError || code == cli.ExitUsage {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	validateV2(t, []byte(out))
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 1 || r.Targets[0].Status != report.TargetBuildFailed || r.Targets[0].CausedBy != "web/tenant/broken" || !strings.Contains(r.Targets[0].CauseError, "missing.yaml") || r.Targets[0].Error == "" {
		t.Errorf("targets %+v", r.Targets)
	}
	_, out, _ = run("check", "--root", root, "--targets", "web/all", "--color", "never")
	if !strings.Contains(out, "build-failed  web/all  caused by web/tenant/broken: ") {
		t.Errorf("text:\n%s", out)
	}
}

// TestCheckRootManyTargets runs nine targets and checks results keep
// discovery order, with distinct IDs per target.
func TestCheckRootManyTargets(t *testing.T) {
	root := writeRepo(t)
	var tenants []string
	for i := range 9 {
		name := fmt.Sprintf("t%d", i)
		tenants = append(tenants, "web/tenant/"+name)
		dir := filepath.Join(root, "web", "tenant", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte("namespace: web-"+name+"\nresources: [../../base]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := run("check", "--root", root, "--targets", "web/tenant/t*", "--format", "json")
	if code == cli.ExitError || code == cli.ExitUsage {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	var got []string
	ids := map[string]bool{}
	for _, tr := range r.Targets {
		got = append(got, tr.Path)
		if tr.Status != report.TargetOK || len(tr.Findings) == 0 {
			t.Errorf("%s: %s, %d findings", tr.Path, tr.Status, len(tr.Findings))
		}
		for _, f := range tr.Findings {
			if ids[f.ID] {
				t.Errorf("duplicate finding ID %s", f.ID)
			}
			ids[f.ID] = true
		}
	}
	if strings.Join(got, ",") != strings.Join(tenants, ",") {
		t.Errorf("order %v, want %v", got, tenants)
	}
}

// TestCheckRootSkippedFilter: --targets filters skipped sources like
// targets, on the cleaned path, and a failed build warns on stderr.
func TestCheckRootSkippedFilter(t *testing.T) {
	root := writeRepo(t)
	app := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: %s}\nspec:\n  source: {repoURL: https://git.example.com/gitops.git, path: %s}\n"
	if err := os.WriteFile(filepath.Join(root, "apps.yaml"), []byte(fmt.Sprintf(app, "acme", "web/tenant/acme")+"---\n"+fmt.Sprintf(app, "gone", "./web/tenant/gone")), 0o600); err != nil {
		t.Fatal(err)
	}
	_, out, _ := run("check", "--root", root, "--targets", "web/tenant/*", "--format", "json")
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 2 || r.Targets[1].Path != "web/tenant/gone" || r.Targets[1].Status != report.TargetSkipped {
		t.Errorf("targets %+v", r.Targets)
	}
	_, out, _ = run("check", "--root", root, "--targets", "web/tenant/acme", "--format", "json")
	if strings.Contains(out, "gone") {
		t.Errorf("a skipped source outside the filter is shown:\n%s", out)
	}
	// Matching only a skipped source is not a typo.
	_, out, errOut := run("check", "--root", root, "--targets", "./web/tenant/gone")
	if !strings.Contains(out, "gone") || strings.Contains(errOut, "matches none") {
		t.Errorf("skipped-only match: stderr %q\n%s", errOut, out)
	}

	_, _, errOut = run("check", "--root", writeRepo(t))
	if !strings.Contains(errOut, "warning: 1 target failed to build and was not checked") {
		t.Errorf("stderr %q", errOut)
	}
}

// TestChanged is the #50 acceptance check through the CLI: a change to one
// tenant's patch checks only that tenant, a shared component checks every
// overlay using it, and a README checks nothing and exits 0.
func TestChanged(t *testing.T) {
	tenant := gitopsRoot + "/deployables/webshop/overlays/prod/tenant/acme/resources.yaml"
	code, out, errOut := run("check", "--root", gitopsRoot, "--changed", tenant, "--format", "json")
	if code != cli.ExitOK {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	validateV2(t, []byte(out))
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 1 || !strings.HasSuffix(r.Targets[0].Path, "/acme") ||
		strings.Join(r.Targets[0].SelectedBy, ",") != "deployables/webshop/overlays/prod/tenant/acme/resources.yaml" ||
		strings.Join(r.Input.Changed, ",") != "deployables/webshop/overlays/prod/tenant/acme/resources.yaml" {
		t.Errorf("report %+v", r)
	}

	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader(gitopsRoot + "/components/ip-whitelist/kongplugin.yaml\n\n" + gitopsRoot + "/README.md\n")
	code = cli.RunEnv([]string{"check", "--root", gitopsRoot, "--changed", "-", "--color", "never"}, cli.Env{Stdout: &stdout, Stderr: &stderr, Stdin: stdin, Getenv: func(string) string { return "" }})
	out = stdout.String()
	if code != cli.ExitOK || strings.Count(out, "changed: components/ip-whitelist/kongplugin.yaml") != 3 || strings.Contains(out, "staging") ||
		!strings.Contains(out, "3 targets affected by 2 changed files") {
		t.Errorf("stdin: code %d, stderr %q\n%s", code, stderr.String(), out)
	}

	code, out, _ = run("check", "--root", gitopsRoot, "--changed", gitopsRoot+"/README.md", "--color", "never")
	if code != cli.ExitOK || !strings.Contains(out, "No target is affected by the 1 changed file.") {
		t.Errorf("README: code %d\n%s", code, out)
	}
	if code, _, errOut := run("check", "--manifests", gitopsRoot, "--changed", "x"); code != cli.ExitUsage || !strings.Contains(errOut, "need --root") {
		t.Errorf("--changed without --root: code %d, %q", code, errOut)
	}
}

// TestDiffBase runs --diff-base against a real git history.
func TestDiffBase(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := writeRepo(t)
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitRun("init", "-q", "-b", "main")
	gitRun("add", ".")
	gitRun("commit", "-q", "-m", "base")
	gitRun("checkout", "-q", "-b", "change")
	if err := os.WriteFile(filepath.Join(root, "web", "tenant", "globex", "kustomization.yaml"), []byte("namespace: web-globex\nresources: [../../base]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun("commit", "-q", "-am", "globex namespace")

	code, out, errOut := run("check", "--root", root, "--diff-base", "main", "--format", "json")
	if code == cli.ExitError || code == cli.ExitUsage {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 1 || r.Targets[0].Path != "web/tenant/globex" || r.Input.DiffBase != "main" {
		t.Errorf("report %+v", r)
	}
	// A root given through a symlink still lists its changed files:
	// git's top level has symlinks resolved, the root does not.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err == nil {
		code, out, errOut = run("check", "--root", link, "--diff-base", "main", "--format", "json")
		r = report.MultiReport{}
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("code %d, stderr %q: %v", code, errOut, err)
		}
		if !slices.Equal(r.Input.Changed, []string{"web/tenant/globex/kustomization.yaml"}) {
			t.Errorf("symlinked root: changed %v", r.Input.Changed)
		}
	}
	if code, _, errOut := run("check", "--root", root, "--diff-base", "no-such-ref"); code != cli.ExitError || !strings.Contains(errOut, "git diff") {
		t.Errorf("bad ref: code %d, %q", code, errOut)
	}
	if code, _, errOut := run("check", "--root", root, "--diff-base", "--output=x"); code != cli.ExitUsage || !strings.Contains(errOut, "not a git ref") {
		t.Errorf("option as ref: code %d, %q", code, errOut)
	}

	// A file moved away is a change to its old path, which the
	// kustomization still names; a non-ASCII name comes through unquoted.
	gitRun("checkout", "-q", "main")
	gitRun("checkout", "-q", "-b", "move")
	if err := os.MkdirAll(filepath.Join(root, "web", "base", "café"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun("mv", "web/base/deployment.yaml", "web/base/café/deployment.yaml")
	gitRun("commit", "-q", "-m", "move")
	code, out, errOut = run("check", "--root", root, "--diff-base", "main", "--format", "json")
	if code == cli.ExitError || code == cli.ExitUsage {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	r = report.MultiReport{}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Targets) != 3 || !slices.Contains(r.Input.Changed, "web/base/café/deployment.yaml") || !slices.Contains(r.Input.Changed, "web/base/deployment.yaml") {
		t.Errorf("moved file: changed %v, %d targets", r.Input.Changed, len(r.Targets))
	}
}

// TestChangedEmptyStdin: an empty pipe narrows the run to nothing, says
// so on stderr once even when "-" is given twice, and the JSON still
// records that the run was narrowed. A changed file outside the root is
// not listed.
func TestChangedEmptyStdin(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := cli.RunEnv([]string{"check", "--root", gitopsRoot, "--changed", "-,-", "--changed", "/elsewhere/x.yaml", "--format", "json"},
		cli.Env{Stdout: &stdout, Stderr: &stderr, Stdin: strings.NewReader(""), Getenv: func(string) string { return "" }})
	if code != cli.ExitOK || strings.Count(stderr.String(), "read no paths from stdin") != 1 || !strings.Contains(stdout.String(), `"changed": []`) {
		t.Errorf("code %d, stderr %q\n%s", code, stderr.String(), stdout.String())
	}
	validateV2(t, stdout.Bytes())
}

// TestTargetsMatchingNothingWarns: a --targets typo checks nothing, so it
// must not pass silently.
func TestTargetsMatchingNothingWarns(t *testing.T) {
	code, out, errOut := run("check", "--root", gitopsRoot, "--targets", "deployables/*/staging", "--color", "never")
	if code != cli.ExitOK || !strings.Contains(out, "No targets found.") || !strings.Contains(errOut, `warning: --targets "deployables/*/staging" matches none of the 4 targets`) {
		t.Errorf("code %d, stderr %q\n%s", code, errOut, out)
	}
}

// TestChangedAboveRoot: in a monorepo the root can be a subfolder whose
// overlays use a base above it. A change there selects them and is listed
// as a ../ path, not dropped and not as a machine path.
func TestChangedAboveRoot(t *testing.T) {
	repo := writeRepo(t)
	root := filepath.Join(repo, "web", "tenant")
	code, out, errOut := run("check", "--root", root, "--changed", filepath.Join(repo, "web", "base", "deployment.yaml"), "--format", "json")
	if code == cli.ExitUsage {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	var r report.MultiReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Input.Changed, []string{"../base/deployment.yaml"}) || len(r.Targets) != 3 {
		t.Errorf("changed %v, %d targets", r.Input.Changed, len(r.Targets))
	}
	for _, tr := range r.Targets {
		if !slices.Equal(tr.SelectedBy, []string{"../base/deployment.yaml"}) {
			t.Errorf("%s selected by %v", tr.Path, tr.SelectedBy)
		}
	}
	_, text, _ := run("check", "--root", root, "--changed", filepath.Join(repo, "web", "base", "deployment.yaml"), "--color", "never")
	if !strings.Contains(text, "affected by 1 changed file") {
		t.Errorf("header:\n%s", text)
	}
}
