package report

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

//go:embed report.html.tmpl
var htmlTemplate string

var htmlTmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"upper": strings.ToUpper,
}).Parse(htmlTemplate))

// htmlView is what the template renders: the report reshaped into
// sections, with nothing the JSON report does not already hold.
type htmlView struct {
	R     *Report
	Title string
	// Base and Target are the drift sides, with Overlay left empty when the
	// path already names it (as DriftSide.label does for the text report).
	Base, Target DriftSide
	Source       string
	Tiles        []htmlTile
	Groups       []htmlGroup
	Severities   []htmlSeverity
	NotRun       []RuleStatus
	Filters      htmlFilters
}

// htmlFilters are the values the findings can be filtered on, each sorted
// and listed once. Namespace "-" stands for cluster-scoped resources.
type htmlFilters struct {
	Severities []htmlTile
	Namespaces []string
	Kinds      []string
	Rules      []string
}

type htmlTile struct {
	Severity string
	Count    int
}

type htmlGroup struct {
	Group
	Findings []htmlFinding
}

type htmlSeverity struct {
	Severity string
	Findings []htmlFinding
}

type htmlFinding struct {
	Finding
	Anchor    string
	Resource  string
	Namespace string
	Evidence  []htmlEvidence
	Diff      []htmlDiffLine
}

// htmlDiffLine is one line of a patch diff and its class: add, del, hunk,
// file or "" for context.
type htmlDiffLine struct {
	Class, Text string
}

type htmlEvidence struct {
	Key, Value string
}

// WriteHTML renders the report as one self-contained HTML page: summary
// counts, root-cause groups, findings from most to least severe, and the
// rules that did not run. CSS is inline and the page makes no external
// requests, so it can be attached to a ticket or opened offline.
func (r *Report) WriteHTML(w io.Writer) error {
	return htmlTmpl.Execute(w, r.htmlView())
}

func (r *Report) htmlView() htmlView {
	v := htmlView{R: r}

	source := r.Input.Path
	if r.Input.Mode == snapshot.ModeCluster {
		source = r.Input.Cluster
	}
	if r.Input.Overlay != "" {
		source += " (overlay " + r.Input.Overlay + ")"
	}
	v.Source = source
	v.Title = "k8s-doctor report"
	if source != "" {
		v.Title += " · " + source
	}
	if d := r.Drift; d != nil {
		v.Title = fmt.Sprintf("k8s-doctor drift · %s → %s", d.Base.label(), d.Target.label())
		v.Base, v.Target = d.Base.labelParts(), d.Target.labelParts()
	}

	for _, s := range rules.Severities() {
		v.Tiles = append(v.Tiles, htmlTile{Severity: s.String(), Count: r.Summary.BySeverity[s.String()]})
	}

	byID := map[string]htmlFinding{}
	bySeverity := map[rules.Severity][]htmlFinding{}
	for i, f := range r.Findings {
		hf := htmlFinding{
			Finding:   f,
			Anchor:    fmt.Sprintf("finding-%d", i+1),
			Resource:  f.Resource.String(),
			Namespace: namespaceKey(f.Resource.Namespace),
		}
		if f.Patch != nil {
			for _, line := range strings.Split(strings.TrimSuffix(f.Patch.Diff, "\n"), "\n") {
				hf.Diff = append(hf.Diff, htmlDiffLine{Class: diffClass(line), Text: line})
			}
		}
		for _, k := range slices.Sorted(maps.Keys(f.Evidence)) {
			hf.Evidence = append(hf.Evidence, htmlEvidence{Key: k, Value: f.Evidence[k]})
		}
		byID[f.ID] = hf // IDs are unique: rule, resource and field path
		bySeverity[f.Severity] = append(bySeverity[f.Severity], hf)
	}
	namespaces, kinds, ruleIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, f := range r.Findings {
		namespaces[namespaceKey(f.Resource.Namespace)] = true
		kinds[f.Resource.Kind] = true
		ruleIDs[f.RuleID] = true
	}
	v.Filters.Namespaces = sortedKeys(namespaces)
	v.Filters.Kinds = sortedKeys(kinds)
	v.Filters.Rules = sortedKeys(ruleIDs)
	for _, s := range rules.Severities() {
		if fs := bySeverity[s]; len(fs) > 0 {
			v.Severities = append(v.Severities, htmlSeverity{Severity: s.String(), Findings: fs})
			v.Filters.Severities = append(v.Filters.Severities, htmlTile{Severity: s.String(), Count: len(fs)})
		}
	}

	for _, g := range r.Groups {
		hg := htmlGroup{Group: g}
		for _, id := range g.FindingIDs {
			if f, ok := byID[id]; ok {
				hg.Findings = append(hg.Findings, f)
			}
		}
		v.Groups = append(v.Groups, hg)
	}

	for _, rs := range r.Rules {
		if rs.Status == StatusNotRun {
			v.NotRun = append(v.NotRun, rs)
		}
	}
	return v
}

func diffClass(line string) string {
	switch {
	case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		return "file"
	case strings.HasPrefix(line, "+"):
		return "add"
	case strings.HasPrefix(line, "-"):
		return "del"
	case strings.HasPrefix(line, "@@"):
		return "hunk"
	}
	return ""
}

// namespaceKey is the filter value for a namespace: "-" for a
// cluster-scoped resource, which has none.
func namespaceKey(ns string) string {
	if ns == "" {
		return "-"
	}
	return ns
}

func sortedKeys(m map[string]bool) []string {
	return slices.Sorted(maps.Keys(m))
}
