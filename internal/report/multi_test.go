package report_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/rbalukja15/k8s-doctor/internal/report"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// compileSchemaV2 compiles the v2 schema.
func compileSchemaV2(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(report.SchemaV2))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource("report.v2.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("report.v2.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestSchemaV2SharesV1Defs keeps the definitions the two schemas share
// identical, so a finding means the same thing in both.
func TestSchemaV2SharesV1Defs(t *testing.T) {
	var v1, v2 struct {
		Defs map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(report.Schema, &v1); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(report.SchemaV2, &v2); err != nil {
		t.Fatal(err)
	}
	for name, def := range v1.Defs {
		if name == "driftSide" {
			continue
		}
		if !reflect.DeepEqual(v2.Defs[name], def) {
			t.Errorf("$defs/%s differs between report.v1.json and report.v2.json", name)
		}
	}
}

func multiFixture(t *testing.T) *report.MultiReport {
	t.Helper()
	snap, err := snapshot.Load("../../fixtures/image-tag-mutable/positive/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	ok := report.TargetFrom(build(t, snap, nil), nil)
	ok.Path, ok.Source, ok.Applications = "apps/web/overlays/prod/tenant/acme", "argocd", []string{"web-acme"}
	clean := report.TargetResult{Path: "apps/web/overlays/staging", Source: "argocd", Status: report.TargetOK}
	failed := report.TargetResult{
		Path: "apps/web/overlays/prod/tenant/globex", Source: "argocd", Status: report.TargetBuildFailed,
		Error: "kustomize build /repo/apps/web/overlays/prod/tenant/globex: accumulating resources:\n" + strings.Repeat("x", 300) + "\nmissing.yaml: no such file",
	}
	skipped := report.TargetResult{Path: "redis", Source: "argocd", Applications: []string{"cache"}, Status: report.TargetSkipped, Error: "Helm chart from a chart repository"}
	rs := build(t, snap, nil).Rules
	return report.NewMulti("test", time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC),
		report.MultiInput{Mode: snapshot.ModeManifest, Root: "/repo"},
		[]report.TargetResult{ok, failed, clean, skipped}, rs)
}

func TestMultiReport(t *testing.T) {
	r := multiFixture(t)
	s := r.Summary
	want := map[string]int{report.TargetOK: 2, report.TargetBuildFailed: 1, report.TargetSkipped: 1, report.TargetAuthFailed: 0, report.TargetUnreachable: 0, report.TargetCollectFailed: 0}
	if s.Targets != 4 || !reflect.DeepEqual(s.ByStatus, want) || s.Total != len(r.Targets[0].Findings) || s.Total == 0 {
		t.Errorf("summary %+v", s)
	}
	if worst, ok := r.WorstSeverity(); !ok || worst.String() != s.Worst {
		t.Errorf("worst %v %v, summary %q", worst, ok, s.Worst)
	}

	var buf bytes.Buffer
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := compileSchemaV2(t).Validate(doc); err != nil {
		t.Errorf("v2 report does not match schema: %v", err)
	}

	buf.Reset()
	if err := r.WriteText(&buf, report.TextOptions{}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, s := range []string{
		"4 targets\n",
		"ok            apps/web/overlays/prod/tenant/acme",
		"build-failed  apps/web/overlays/prod/tenant/globex  accumulating resources: xxx",
		" … ",
		"missing.yaml: no such file\n",
		"skipped       redis",
		"Helm chart from a chart repository",
		"== apps/web/overlays/prod/tenant/acme (web-acme)",
		"4 targets · 1 build failed · 1 skipped · ",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("text is missing %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "kustomize build /repo") || strings.Contains(out, "== apps/web/overlays/staging") {
		t.Errorf("text repeats the build prefix or a clean target's section:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "build-failed") && len(line) > 300 {
			t.Errorf("build error line is %d bytes", len(line))
		}
	}
}

func TestSchemaV2RejectsBadTargets(t *testing.T) {
	schema := compileSchemaV2(t)
	for name, mutate := range map[string]func(*report.MultiReport){
		"ok with error":           func(r *report.MultiReport) { r.Targets[0].Error = "boom" },
		"build-failed, no error":  func(r *report.MultiReport) { r.Targets[1].Error = "" },
		"build-failed, findings":  func(r *report.MultiReport) { r.Targets[1].Findings = r.Targets[0].Findings },
		"unknown status":          func(r *report.MultiReport) { r.Targets[2].Status = "pending" },
		"v1 version":              func(r *report.MultiReport) { r.SchemaVersion = "v1" },
		"missing byStatus status": func(r *report.MultiReport) { delete(r.Summary.ByStatus, report.TargetSkipped) },
	} {
		r := multiFixture(t)
		mutate(r)
		var buf bytes.Buffer
		if err := r.WriteJSON(&buf); err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if schema.Validate(doc) == nil {
			t.Errorf("%s: schema accepted an invalid report", name)
		}
	}
}

func TestTargetFindingIDs(t *testing.T) {
	ref := snapshot.ResourceRef{Kind: "Deployment", Namespace: "shop", Name: "web"}
	a := rules.TargetFindingID("tenant/acme", "r", ref, "spec")
	b := rules.TargetFindingID("tenant/globex", "r", ref, "spec")
	if a == b || a == rules.FindingID("r", ref, "spec") || rules.TargetFindingID("", "r", ref, "spec") != rules.FindingID("r", ref, "spec") {
		t.Errorf("ids: %s %s", a, b)
	}
	if a != rules.TargetFindingID("tenant/acme", "r", ref, "spec") {
		t.Error("not stable")
	}
	fs := []rules.Finding{{RuleID: "r", Resource: ref, FieldPath: "spec"}}
	rules.ScopeIDs(fs, "tenant/acme")
	if fs[0].ID != a {
		t.Errorf("ScopeIDs gave %s", fs[0].ID)
	}
}

// TestTargetNotRun: a rule that ran for the run but not on one target (it
// failed on that target's objects) is kept on the target and shown.
func TestTargetNotRun(t *testing.T) {
	r := multiFixture(t)
	runWide := r.Rules
	rep := &report.Report{Rules: append([]report.RuleStatus(nil), runWide...)}
	for i, rs := range rep.Rules {
		if rs.Status == report.StatusRun {
			rep.Rules[i].Status, rep.Rules[i].Reason = report.StatusNotRun, "panic: boom"
			break
		}
	}
	tr := report.TargetFrom(rep, runWide)
	if len(tr.NotRun) != 1 || tr.NotRun[0].Reason != "panic: boom" {
		t.Fatalf("notRun %+v", tr.NotRun)
	}
	tr.Path, tr.Source = "apps/web/overlays/qa", "leaf"
	r = report.NewMulti("test", time.Now(), r.Input, []report.TargetResult{tr}, runWide)
	var buf bytes.Buffer
	if err := r.WriteText(&buf, report.TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "1 rule did not run: "+tr.NotRun[0].ID) {
		t.Errorf("text:\n%s", buf.String())
	}
	buf.Reset()
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := compileSchemaV2(t).Validate(doc); err != nil {
		t.Errorf("schema: %v", err)
	}
}
