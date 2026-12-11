package report_test

import (
	"bytes"
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/rbalukja15/k8s-doctor/internal/config"
	"github.com/rbalukja15/k8s-doctor/internal/fixtures"
	"github.com/rbalukja15/k8s-doctor/internal/report"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

func renderHTML(t *testing.T, r *report.Report) string {
	t.Helper()
	var buf bytes.Buffer
	if err := r.WriteHTML(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// externalRef matches anything that would make the page fetch another
// resource when opened, or link out: any attribute whose value is an
// absolute URL, and meta refresh. A URL in text is fine: gateway findings quote upstream URLs, and rule descriptions name
// http://svc.ns.
var externalRef = regexp.MustCompile(`(?i)<link|<img|<iframe|@import|url\(|\ssrc=|=\s*["']?https?://|=\s*["']?//|http-equiv|fetch\(|XMLHttpRequest|import\(`)

var findingID = regexp.MustCompile(`data-finding-id="([^"]*)"`)

// TestHTMLForEveryFixture renders every fixture and checks the page is
// self-contained, lists every finding once, and ranks them most severe
// first.
func TestHTMLForEveryFixture(t *testing.T) {
	all, err := fixtures.Discover("../../fixtures")
	if err != nil {
		t.Fatal(err)
	}
	rendered := 0
	for _, f := range all {
		snap, err := f.Snapshot()
		if err != nil {
			continue
		}
		r := build(t, snap, nil)
		out := renderHTML(t, r)
		rendered++
		if m := externalRef.FindString(out); m != "" {
			t.Errorf("%s: HTML is not self-contained, found %q", f.Name, m)
		}
		var got []string
		for _, m := range findingID.FindAllStringSubmatch(out, -1) {
			got = append(got, html.UnescapeString(m[1]))
		}
		if len(got) != len(r.Findings) {
			t.Fatalf("%s: HTML lists %d findings, report has %d", f.Name, len(got), len(r.Findings))
		}
		last := rules.SeverityCritical + 1
		for i, id := range got {
			if id != r.Findings[i].ID {
				t.Errorf("%s: finding %d is %q, want %q", f.Name, i, id, r.Findings[i].ID)
			}
			if s := r.Findings[i].Severity; s > last {
				t.Errorf("%s: %s (%s) comes after a less severe finding", f.Name, id, s)
			} else {
				last = s
			}
		}
	}
	if rendered == 0 {
		t.Fatal("no fixtures rendered")
	}
}

// TestHTMLFromJSON checks the page renders the same from a report read back
// from its JSON as from the in-memory report, so the JSON stays the single
// source of truth.
func TestHTMLFromJSON(t *testing.T) {
	snap, err := snapshot.Load("../../fixtures/probe-liveness-missing/positive/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	off := false
	r := build(t, snap, &config.Config{Rules: map[string]config.RuleConfig{"image-tag-mutable": {Enabled: &off}}})
	var buf bytes.Buffer
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var decoded report.Report
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	want := renderHTML(t, r)
	if got := renderHTML(t, &decoded); got != want {
		t.Error("HTML rendered from the JSON report differs from the in-memory one")
	}
	for _, s := range []string{"Not run", "image-tag-mutable", "disabled in config", "Why it matters", "Kubernetes never restarts it", "probe-liveness-missing"} {
		if !strings.Contains(want, s) {
			t.Errorf("HTML is missing %q", s)
		}
	}
}

// TestHTMLFilters checks the filter bar offers each namespace, kind and
// rule of the findings once, and that each finding carries the attributes
// the filters match on.
func TestHTMLFilters(t *testing.T) {
	r := &report.Report{
		SchemaVersion: report.SchemaVersion,
		Tool:          report.Tool{Name: "k8s-doctor", Version: "test"},
		Input:         report.Input{Mode: snapshot.ModeManifest, Path: "deploy"},
		Summary:       report.Summary{Total: 3, BySeverity: map[string]int{"high": 2, "low": 1}},
		Findings: []report.Finding{
			{Finding: rules.Finding{ID: "a", RuleID: "rule-b", Severity: rules.SeverityHigh, Resource: snapshot.ResourceRef{Kind: "Deployment", Namespace: "acme", Name: "web"}}},
			{Finding: rules.Finding{ID: "b", RuleID: "rule-a", Severity: rules.SeverityHigh, Resource: snapshot.ResourceRef{Kind: "Deployment", Namespace: "globex", Name: "web"}}},
			{Finding: rules.Finding{ID: "c", RuleID: "rule-a", Severity: rules.SeverityLow, Resource: snapshot.ResourceRef{Kind: "ClusterRole", Name: "admin"}}},
		},
	}
	out := renderHTML(t, r)
	for _, s := range []string{
		`<input type="checkbox" name="severity" value="high" checked> high (2)`,
		`<input type="checkbox" name="severity" value="low" checked> low (1)`,
		`<option value="-">(cluster-scoped)</option><option value="acme">acme</option><option value="globex">globex</option>`,
		`<option>ClusterRole</option><option>Deployment</option>`,
		`<option>rule-a</option><option>rule-b</option>`,
		`data-finding-id="c" data-severity="low" data-namespace="-" data-kind="ClusterRole" data-rule="rule-a"`,
		`<script>`,
	} {
		if !strings.Contains(out, s) {
			t.Errorf("HTML is missing %q", s)
		}
	}
	if strings.Contains(out, `value="medium"`) {
		t.Error("filter offers a severity with no findings")
	}
	// One finding needs no filters.
	r.Findings = r.Findings[:1]
	if out := renderHTML(t, r); strings.Contains(out, `id="filters"`) || strings.Contains(out, "<script") {
		t.Error("a single finding still gets the filter bar")
	}
}

// TestHTMLFilterValuesMatchFindings checks, for every fixture, that each
// value a finding carries in a data attribute is one the filter bar offers,
// so no finding can be filtered out for good.
func TestHTMLFilterValuesMatchFindings(t *testing.T) {
	all, err := fixtures.Discover("../../fixtures")
	if err != nil {
		t.Fatal(err)
	}
	attr := regexp.MustCompile(`data-(severity|namespace|kind|rule)="([^"]*)"`)
	checked := 0
	for _, f := range all {
		snap, err := f.Snapshot()
		if err != nil {
			continue
		}
		r := build(t, snap, nil)
		if len(r.Findings) < 2 {
			continue
		}
		out := renderHTML(t, r)
		form := out[strings.Index(out, `id="filters"`):strings.Index(out, "</form>")]
		for _, m := range attr.FindAllStringSubmatch(out, -1) {
			var offered bool
			switch m[1] {
			case "severity":
				offered = strings.Contains(form, `name="severity" value="`+m[2]+`"`)
			case "namespace":
				offered = strings.Contains(form, `<option value="`+m[2]+`">`)
			default:
				offered = strings.Contains(form, "<option>"+m[2]+"</option>")
			}
			if !offered {
				t.Errorf("%s: data-%s=%q is not offered by the filter bar", f.Name, m[1], m[2])
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("no filter attributes checked")
	}
}

func TestHTMLClean(t *testing.T) {
	snap, err := snapshot.Load("../../fixtures/clean/well-configured/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	out := renderHTML(t, build(t, snap, nil))
	if !strings.Contains(out, "No findings.") || strings.Contains(out, "data-finding-id") {
		t.Errorf("clean report HTML:\n%s", out)
	}
}

// TestHTMLEscapes feeds markup through every user-controlled field.
func TestHTMLEscapes(t *testing.T) {
	const evil = `<script>alert(1)</script>`
	r := &report.Report{
		SchemaVersion: report.SchemaVersion,
		Tool:          report.Tool{Name: "k8s-doctor", Version: "test"},
		GeneratedAt:   time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC),
		Input:         report.Input{Mode: snapshot.ModeManifest, Path: evil},
		Summary:       report.Summary{Total: 1, BySeverity: map[string]int{"high": 1}},
		Findings: []report.Finding{{
			Finding: rules.Finding{
				ID: `x" onmouseover="alert(1)`, RuleID: "r", Severity: rules.SeverityHigh,
				Resource:  snapshot.ResourceRef{Kind: "Deployment", Namespace: "acme", Name: evil},
				FieldPath: evil, Message: evil, Evidence: map[string]string{evil: evil},
			},
			Explanation: report.Explanation{Text: evil, Source: report.SourceRule},
		}},
		Groups: []report.Group{{ID: "g", Title: evil, Severity: rules.SeverityHigh, FindingIDs: []string{`x" onmouseover="alert(1)`}, Narrative: evil}},
	}
	out := renderHTML(t, r)
	if strings.Contains(out, "<script") || strings.Contains(out, `" onmouseover=`) {
		t.Errorf("markup was not escaped:\n%s", out)
	}

	// A second finding brings in the filter bar and its script, which read
	// namespace, kind and rule back from data attributes and options.
	second := r.Findings[0]
	second.ID = "second"
	second.Resource = snapshot.ResourceRef{Kind: evil, Namespace: evil, Name: evil}
	second.RuleID = evil
	r.Findings = append(r.Findings, second)
	out = renderHTML(t, r)
	if n := strings.Count(out, "<script"); n != 1 {
		t.Errorf("want only the page's own script, found %d <script tags", n)
	}
	if strings.Contains(out, `" onmouseover=`) || strings.Contains(out, "<script>alert") {
		t.Errorf("markup was not escaped with the filter bar:\n%s", out)
	}
}

// TestHTMLGroups checks root-cause groups come before the findings and link
// to them.
func TestHTMLGroups(t *testing.T) {
	snap, err := snapshot.Load("../../fixtures/image-tag-mutable/positive/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	r := build(t, snap, nil)
	r.Groups = []report.Group{{
		ID: "g1", Title: "Images are not pinned", Severity: r.Findings[0].Severity,
		FindingIDs: []string{r.Findings[0].ID}, Narrative: "One base image tag drives these.",
	}}
	out := renderHTML(t, r)
	g := strings.Index(out, "Root causes")
	f := strings.Index(out, `data-finding-id=`)
	if g < 0 || f < 0 || g > f {
		t.Fatalf("root causes at %d, first finding at %d", g, f)
	}
	for _, s := range []string{"Images are not pinned", "One base image tag drives these.", `href="#finding-1"`, `id="finding-1"`} {
		if !strings.Contains(out, s) {
			t.Errorf("HTML is missing %q", s)
		}
	}
}

func TestHTMLDrift(t *testing.T) {
	r := driftReport(t, "staging", "prod/tenant/acme")
	out := renderHTML(t, r)
	for _, s := range []string{"Overlay drift", "base", "target", "staging", "acme", "drift-resource-missing", "→"} {
		if !strings.Contains(out, s) {
			t.Errorf("drift HTML is missing %q", s)
		}
	}
	clean := renderHTML(t, driftReport(t, "prod/tenant/acme", "prod/tenant/globex"))
	if !strings.Contains(clean, "No drift between the two overlays.") {
		t.Error("clean drift HTML does not say there is no drift")
	}
}

// TestHTMLDriftLabelsAndTime checks an overlay named like its path is not
// repeated, as in the text report, and the time shows in UTC whatever
// offset the JSON carried.
func TestHTMLDriftLabelsAndTime(t *testing.T) {
	r := &report.Report{
		SchemaVersion: report.SchemaVersion,
		Tool:          report.Tool{Name: "k8s-doctor", Version: "test"},
		GeneratedAt:   time.Date(2026, 12, 4, 13, 0, 0, 0, time.FixedZone("", 2*60*60)),
		Input:         report.Input{Mode: snapshot.ModeManifest, Path: "acme", Overlay: "acme"},
		Drift: &report.Drift{
			Base:   report.DriftSide{Path: "staging", Overlay: "staging"},
			Target: report.DriftSide{Path: "prod/tenant/acme", Overlay: "acme"},
		},
		Summary: report.Summary{BySeverity: map[string]int{}},
	}
	out := renderHTML(t, r)
	if strings.Contains(out, "(staging)") {
		t.Error("base overlay is repeated after a path that already names it")
	}
	if !strings.Contains(out, "(acme)") {
		t.Error("target overlay name is missing")
	}
	if !strings.Contains(out, "2026-12-04 11:00 UTC") {
		t.Error("generated time is not shown in UTC")
	}
}

// TestPatchInReport checks a drafted patch validates against the schema and
// renders, escaped, in the text and HTML reports.
func TestPatchInReport(t *testing.T) {
	snap, err := snapshot.Load("../../fixtures/image-tag-mutable/positive/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	r := build(t, snap, nil)
	diff := "--- a/web.yaml\n+++ b/web.yaml\n@@ -1,2 +1,2 @@\n kind: Deployment\n-image: <script>alert(1)</script>\n+image: web@sha256:abc\n"
	r.Findings[0].Patch = &report.Patch{Action: report.PatchModify, Resource: snapshot.ResourceRef{Kind: "Deployment", Namespace: "shop", Name: "web"}, Diff: diff, Note: "Check the <digest>."}

	var buf bytes.Buffer
	if err := r.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := compileSchema(t).Validate(doc); err != nil {
		t.Errorf("report with a patch does not match schema: %v", err)
	}

	out := renderHTML(t, r)
	if strings.Contains(out, "<script>alert") || strings.Contains(out, "<digest>") {
		t.Error("patch was not escaped")
	}
	for _, s := range []string{`class="patch"`, `class="add"`, `class="del"`, `class="hunk"`, "web@sha256:abc", "Check the &lt;digest&gt;."} {
		if !strings.Contains(out, s) {
			t.Errorf("HTML is missing %q", s)
		}
	}

	buf.Reset()
	if err := r.WriteText(&buf, report.TextOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Suggested patch (modify "+r.Findings[0].Patch.Resource.String()+"):") || !strings.Contains(buf.String(), "+image: web@sha256:abc") {
		t.Errorf("text report:\n%s", buf.String())
	}
}
