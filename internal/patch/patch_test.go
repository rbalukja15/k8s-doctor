package patch

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
)

// schemaDir is where make schemas puts the schemas; keep the version in
// step with K8S_SCHEMA_VERSION in the Makefile.
const schemaDir = "../../.cache/schemas/v1.31.0-standalone-strict"

// drafter loads testdata/app. CI fetches the schemas before testing, so
// there a missing directory fails the test; locally it skips with a hint.
func drafter(t *testing.T) (*Drafter, []rules.Finding) {
	t.Helper()
	return drafterFor(t, "testdata/app", schemaDir)
}

func drafterFor(t *testing.T, dir, schemas string) (*Drafter, []rules.Finding) {
	t.Helper()
	if _, err := os.Stat(schemaDir); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("schemas missing in CI: %v", err)
		}
		t.Skip("Kubernetes schemas not fetched; run make schemas")
	}
	snap, err := collector.Manifests(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs, err := collector.Documents(dir)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := rules.NewEngine(checks.Registry(), nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := New(docs, snap, engine, schemas)
	if err != nil {
		t.Fatal(err)
	}
	return d, engine.Run(snap).Findings
}

func findingFor(t *testing.T, fs []rules.Finding, rule string) rules.Finding {
	t.Helper()
	for _, f := range fs {
		if f.RuleID == rule {
			return f
		}
	}
	t.Fatalf("no %s finding", rule)
	return rules.Finding{}
}

func TestDraftAll(t *testing.T) {
	d, fs := drafter(t)
	patches, suppressed := d.DraftAll(fs)
	for _, rule := range []string{
		"security-privileged", "image-pull-policy-stale", "pdb-missing", "probe-readiness-missing",
		"probe-liveness-missing", "resources-memory-limit-missing", "security-run-as-root",
		"security-root-filesystem-writable", "spread-missing",
	} {
		f := findingFor(t, fs, rule)
		p, ok := patches[f.ID]
		if !ok {
			t.Errorf("%s: no patch (suppressed: %+v)", rule, suppressed)
			continue
		}
		if p.FindingID != f.ID || !strings.HasPrefix(p.Diff, "--- a/") || !strings.Contains(p.Diff, "\n+") {
			t.Errorf("%s: patch %+v", rule, p)
		}
	}
	if _, ok := patches[findingFor(t, fs, "image-tag-mutable").ID]; ok {
		t.Error("image-tag-mutable has no template, so it must get no patch")
	}

	pdb := patches[findingFor(t, fs, "pdb-missing").ID]
	if pdb.Action != ActionCreate || pdb.Resource.String() != "PodDisruptionBudget/shop/web" ||
		!strings.Contains(pdb.Diff, "+  maxUnavailable: 1") || !strings.Contains(pdb.Diff, "--- a/poddisruptionbudget/shop/web.yaml") {
		t.Errorf("pdb patch: %+v\n%s", pdb, pdb.Diff)
	}
	mem := patches[findingFor(t, fs, "resources-memory-limit-missing").ID]
	if !strings.Contains(mem.Diff, "+            memory: 256Mi") || mem.Note == "" {
		t.Errorf("memory patch:\n%s", mem.Diff)
	}
	probe := patches[findingFor(t, fs, "probe-readiness-missing").ID]
	if !strings.Contains(probe.Diff, "+            port: 8080") {
		t.Errorf("probe patch:\n%s", probe.Diff)
	}
}

// TestGateRerunSuppressesNoOp is the acceptance test: a patch that is valid
// but does not clear its finding is suppressed.
func TestGateRerunSuppressesNoOp(t *testing.T) {
	d, fs := drafter(t)
	f := findingFor(t, fs, "image-pull-policy-stale")
	withTemplate(t, f.RuleID, setTo("IfNotPresent", ""))
	_, err := d.Draft(f)
	if err == nil || !strings.Contains(err.Error(), "gate 2") || !strings.Contains(err.Error(), "still reported") {
		t.Fatalf("err = %v", err)
	}
}

func TestGateRerunSuppressesNewFinding(t *testing.T) {
	d, fs := drafter(t)
	f := findingFor(t, fs, "security-root-filesystem-writable")
	// Fixes the finding, but puts the pod on the host network.
	withTemplate(t, f.RuleID, func(obj map[string]any, f rules.Finding) (edit, bool) {
		podSpec := parent(parent(parent(f.FieldPath)))
		return edit{}, set(obj, f.FieldPath, true) == nil && set(obj, podSpec+".hostNetwork", true) == nil
	})
	_, err := d.Draft(f)
	if err == nil || !strings.Contains(err.Error(), "new finding: security-host-namespace") {
		t.Fatalf("err = %v", err)
	}
}

func TestGateSchemaSuppressesInvalid(t *testing.T) {
	d, fs := drafter(t)
	f := findingFor(t, fs, "image-pull-policy-stale")
	withTemplate(t, f.RuleID, func(obj map[string]any, f rules.Finding) (edit, bool) {
		return edit{}, set(obj, f.FieldPath, "Always") == nil && set(obj, parent(f.FieldPath)+".pullPolicyy", "Always") == nil
	})
	_, err := d.Draft(f)
	if err == nil || !strings.Contains(err.Error(), "gate 1") {
		t.Fatalf("err = %v", err)
	}
	_, suppressed := d.DraftAll([]rules.Finding{f})
	if len(suppressed) != 1 || suppressed[0].FindingID != f.ID {
		t.Errorf("suppressed = %+v", suppressed)
	}
}

func TestNoTemplateIsNotSuppressed(t *testing.T) {
	d, fs := drafter(t)
	f := findingFor(t, fs, "image-tag-mutable")
	if _, err := d.Draft(f); !errors.Is(err, errNoDraft) {
		t.Errorf("err = %v", err)
	}
	if _, suppressed := d.DraftAll([]rules.Finding{f}); len(suppressed) != 0 {
		t.Errorf("a finding without a template counts as suppressed: %+v", suppressed)
	}
}

func TestNewNeedsSchemas(t *testing.T) {
	snap, err := collector.Manifests("testdata/app")
	if err != nil {
		t.Fatal(err)
	}
	engine, _ := rules.NewEngine(checks.Registry(), nil)
	if _, err := New(nil, snap, engine, t.TempDir()+"/missing"); !errors.Is(err, ErrNoSchemas) {
		t.Errorf("err = %v", err)
	}
}

func withTemplate(t *testing.T, rule string, tmpl template) {
	t.Helper()
	old := templates[rule]
	templates[rule] = tmpl
	t.Cleanup(func() { templates[rule] = old })
}

func TestUnifiedDiff(t *testing.T) {
	a := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\n"
	b := "a\nB\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\n"
	got := unifiedDiff("x.yaml", a, b)
	want := "--- a/x.yaml\n+++ b/x.yaml\n" +
		"@@ -1,5 +1,5 @@\n a\n-b\n+B\n c\n d\n e\n" +
		"@@ -9,3 +9,4 @@\n i\n j\n k\n+l\n"
	if got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
	if unifiedDiff("x", a, a) != "" {
		t.Error("equal inputs give a diff")
	}
	if got := unifiedDiff("n.yaml", "", "x\n"); got != "--- a/n.yaml\n+++ b/n.yaml\n@@ -0,0 +1,1 @@\n+x\n" {
		t.Errorf("creation diff:\n%s", got)
	}
}

func TestPaths(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}}}
	if err := set(obj, "spec.containers[name=app].securityContext.privileged", false); err != nil {
		t.Fatal(err)
	}
	if v, ok := get(obj, "spec.containers[name=app].securityContext.privileged"); !ok || v != false {
		t.Errorf("get = %v, %v", v, ok)
	}
	if err := set(obj, "spec.containers[name=missing].image", "x"); err == nil {
		t.Error("set created a list item")
	}
	del(obj, "spec.containers[name=app].securityContext.privileged")
	if _, ok := get(obj, "spec.containers[name=app].securityContext.privileged"); ok {
		t.Error("del left the value")
	}
}

// TestTemplatesRefuse covers every case where a template must not guess.
func TestTemplatesRefuse(t *testing.T) {
	container := func(fields map[string]any) map[string]any {
		c := map[string]any{"name": "app"}
		for k, v := range fields {
			c[k] = v
		}
		return map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{c}}}}}
	}
	const at = "spec.template.spec.containers[name=app]."
	ports := func(ps ...map[string]any) map[string]any {
		list := make([]any, len(ps))
		for i, p := range ps {
			list[i] = p
		}
		return container(map[string]any{"ports": list})
	}
	tcp := func(n int) map[string]any { return map[string]any{"containerPort": n} }
	udp := func(n int) map[string]any { return map[string]any{"containerPort": n, "protocol": "UDP"} }
	for name, tc := range map[string]struct {
		tmpl template
		obj  map[string]any
		f    rules.Finding
	}{
		"run as root explicitly":      {runAsNonRoot, container(nil), rules.Finding{FieldPath: at + "securityContext.runAsNonRoot", Evidence: map[string]string{"runAsUser": "0"}}},
		"memory limit, no request":    {memoryLimitFromRequest, container(nil), rules.Finding{FieldPath: at + "resources.limits.memory"}},
		"probe, no ports":             {tcpProbe, container(nil), rules.Finding{FieldPath: at + "readinessProbe"}},
		"probe, two TCP ports":        {tcpProbe, ports(tcp(8080), tcp(9090)), rules.Finding{FieldPath: at + "livenessProbe"}},
		"probe, only UDP":             {tcpProbe, ports(udp(53)), rules.Finding{FieldPath: at + "livenessProbe"}},
		"spread, no selector":         {spreadByHostname, container(nil), rules.Finding{FieldPath: "spec.template.spec.topologySpreadConstraints"}},
		"PDB, no selector":            {newPDB, container(nil), rules.Finding{}},
		"API version, no replacement": {replaceAPIVersion, map[string]any{"apiVersion": "extensions/v1beta1"}, rules.Finding{}},
	} {
		if _, ok := tc.tmpl(tc.obj, tc.f); ok {
			t.Errorf("%s: the template drafted a patch", name)
		}
	}

	obj := ports(udp(53), tcp(8080))
	if _, ok := tcpProbe(obj, rules.Finding{FieldPath: at + "readinessProbe"}); !ok {
		t.Fatal("one TCP port next to a UDP port: no probe")
	}
	if v, _ := get(obj, at+"readinessProbe.tcpSocket.port"); v != 8080 {
		t.Errorf("probe port %v, want the TCP port", v)
	}
	if _, ok := get(obj, at+"readinessProbe.initialDelaySeconds"); ok {
		t.Error("readiness probe got a start delay")
	}
	e, _ := tcpProbe(obj, rules.Finding{RuleID: "probe-liveness-missing", FieldPath: at + "livenessProbe"})
	if v, _ := get(obj, at+"livenessProbe.initialDelaySeconds"); v != 30 || !strings.Contains(e.note, "startupProbe") {
		t.Errorf("liveness probe delay %v, note %q", v, e.note)
	}
}

// TestCreatedNamesDoNotClash: a Deployment and a StatefulSet named web each
// get a PDB, under different names.
func TestCreatedNamesDoNotClash(t *testing.T) {
	d, fs := drafterFor(t, "testdata/samename", schemaDir)
	var pdbFindings []rules.Finding
	for _, f := range fs {
		if f.RuleID == "pdb-missing" {
			pdbFindings = append(pdbFindings, f)
		}
	}
	if len(pdbFindings) != 2 {
		t.Fatalf("want 2 pdb-missing findings, got %d", len(pdbFindings))
	}
	patches, suppressed := d.DraftAll(pdbFindings)
	if len(patches) != 2 || len(suppressed) != 0 {
		t.Fatalf("patches %+v, suppressed %+v", patches, suppressed)
	}
	names := map[string]bool{}
	for _, p := range patches {
		names[p.Resource.Name] = true
	}
	if !names["web"] || !names["web-statefulset"] {
		t.Errorf("PDB names %v", names)
	}
}

// TestMissingSchemaIsSetup: a schema directory without the kind's schema
// is reported as a setup problem, not as a bad patch.
func TestMissingSchemaIsSetup(t *testing.T) {
	d, fs := drafterFor(t, "testdata/app", t.TempDir())
	_, suppressed := d.DraftAll(fs)
	if len(suppressed) == 0 {
		t.Fatal("nothing suppressed")
	}
	for _, s := range suppressed {
		if !s.Setup || !strings.Contains(s.Reason, "could not find schema") {
			t.Errorf("%+v", s)
		}
	}
}

func TestUnifiedDiffLongCommonEnds(t *testing.T) {
	var a, b strings.Builder
	for i := range 2000 {
		line := "line " + strings.Repeat("x", i%7) + "\n"
		a.WriteString(line)
		if i == 1000 {
			b.WriteString("changed\n")
			continue
		}
		b.WriteString(line)
	}
	got := unifiedDiff("big.yaml", a.String(), b.String())
	// One removed line, and one added line next to the "+++" header.
	if !strings.Contains(got, "@@ -998,7 +998,7 @@\n") || strings.Count(got, "\n-line") != 1 || strings.Count(got, "\n+") != 2 {
		t.Errorf("diff:\n%s", got)
	}
}
