package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// SchemaVersionV2 is the multi-target report format (#41), validated by
// schema/report.v2.json. A single-input run still writes v1.
const SchemaVersionV2 = "v2"

// Target statuses.
const (
	TargetOK          = "ok"
	TargetBuildFailed = "build-failed"
	TargetSkipped     = "skipped"
	// A context of a multi-context cluster run (#53) that could not be
	// collected: its credentials were rejected, its API server did not
	// answer, or something else failed.
	TargetAuthFailed    = "auth-failed"
	TargetUnreachable   = "unreachable"
	TargetCollectFailed = "collect-failed"
)

// TargetStatuses lists every target status, in report order.
func TargetStatuses() []string {
	return []string{TargetOK, TargetBuildFailed, TargetSkipped, TargetAuthFailed, TargetUnreachable, TargetCollectFailed}
}

// CollectFailed reports whether the status is one of a context that could
// not be collected.
func CollectFailed(status string) bool {
	return status == TargetAuthFailed || status == TargetUnreachable || status == TargetCollectFailed
}

// MultiReport is the v2 report: one result per target of a repository.
type MultiReport struct {
	SchemaVersion string         `json:"schemaVersion"`
	Tool          Tool           `json:"tool"`
	GeneratedAt   time.Time      `json:"generatedAt"`
	Input         MultiInput     `json:"input"`
	Summary       MultiSummary   `json:"summary"`
	Targets       []TargetResult `json:"targets"`
	Rules         []RuleStatus   `json:"rules"`
}

// MultiInput describes what a multi-target run analyzed.
type MultiInput struct {
	Mode snapshot.Mode `json:"mode"`
	// Root is the repository root, as given, of a --root run.
	Root string `json:"root,omitempty"`
	// Contexts are the kubeconfig contexts of a cluster run over several
	// contexts.
	Contexts []string `json:"contexts,omitempty"`
	// Filter is the --targets pattern, when one narrowed the targets.
	Filter string `json:"filter,omitempty"`
	// Changed are the changed files that narrowed the run to the targets
	// they affect (--changed or --diff-base), relative to the root when
	// inside it. Nil when the run was not narrowed, and an empty list (still
	// written) when it was narrowed by a change that names no file.
	Changed []string `json:"changed,omitzero"`
	// DiffBase is the git ref --diff-base compared against.
	DiffBase string `json:"diffBase,omitempty"`
	LLM      bool   `json:"llm"`
}

// MultiSummary totals the run across targets.
type MultiSummary struct {
	Targets int `json:"targets"`
	// ByStatus always has every target status as a key.
	ByStatus map[string]int `json:"byStatus"`
	Total    int            `json:"total"`
	// BySeverity always has all four severities as keys.
	BySeverity  map[string]int `json:"bySeverity"`
	Worst       string         `json:"worst,omitempty"`
	RulesRun    int            `json:"rulesRun"`
	RulesNotRun int            `json:"rulesNotRun"`
}

// TargetResult is one target's outcome.
type TargetResult struct {
	// Path is relative to the root, with forward slashes. For a skipped
	// Application source it is the path or chart the source names.
	Path string `json:"path"`
	// Source is how the target was found: argocd or leaf, or context for a
	// kubeconfig context. It is empty for a file discovery could not read.
	Source       string   `json:"source,omitempty"`
	Applications []string `json:"applications,omitempty"`
	Overlay      string   `json:"overlay,omitempty"`
	Status       string   `json:"status"`
	// Error is the build error of a build-failed target, or the reason a
	// target was skipped.
	Error string `json:"error,omitempty"`
	// CausedBy names the deepest failing kustomization when a target fails
	// because of one it includes (#40), and CauseError is that
	// kustomization's own build error. Error keeps the target's.
	CausedBy   string `json:"causedBy,omitempty"`
	CauseError string `json:"causeError,omitempty"`
	// NotRun are rules that did not run on this target although they ran
	// for the run as a whole: a rule that failed on its objects.
	NotRun []RuleNotRun `json:"notRun,omitempty"`
	// SelectedBy are the changed files that reach this target, in a run
	// narrowed by a change.
	SelectedBy []string  `json:"selectedBy,omitempty"`
	Findings   []Finding `json:"findings"`
	Groups     []Group   `json:"groups"`
}

// NewMulti assembles a v2 report and fills its summary. rules are the rule
// statuses, the same for every target of one mode.
func NewMulti(version string, now time.Time, in MultiInput, targets []TargetResult, ruleStatuses []RuleStatus) *MultiReport {
	r := &MultiReport{
		SchemaVersion: SchemaVersionV2,
		Tool:          Tool{Name: "k8s-doctor", Version: version},
		GeneratedAt:   now.UTC(),
		Input:         in,
		Targets:       targets,
		Rules:         ruleStatuses,
	}
	if r.Targets == nil {
		r.Targets = []TargetResult{}
	}
	if r.Rules == nil {
		r.Rules = []RuleStatus{}
	}
	s := MultiSummary{Targets: len(r.Targets), ByStatus: map[string]int{}, BySeverity: map[string]int{}}
	for _, st := range TargetStatuses() {
		s.ByStatus[st] = 0
	}
	for _, sev := range rules.Severities() {
		s.BySeverity[sev.String()] = 0
	}
	var worst rules.Severity
	for i := range r.Targets {
		t := &r.Targets[i]
		if t.Findings == nil {
			t.Findings = []Finding{}
		}
		if t.Groups == nil {
			t.Groups = []Group{}
		}
		s.ByStatus[t.Status]++
		for _, f := range t.Findings {
			s.BySeverity[f.Severity.String()]++
			worst = max(worst, f.Severity)
		}
		s.Total += len(t.Findings)
	}
	if worst.Valid() {
		s.Worst = worst.String()
	}
	for _, rs := range r.Rules {
		if rs.Status == StatusNotRun {
			s.RulesNotRun++
		} else {
			s.RulesRun++
		}
	}
	r.Summary = s
	return r
}

// RuleNotRun is a rule that did not run on one target, and why.
type RuleNotRun struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// TargetFrom moves a single-input report's findings and groups into a
// target result. Rules that did not run on it but are run in runWide, the
// run's rule statuses, are kept as the target's NotRun.
func TargetFrom(rep *Report, runWide []RuleStatus) TargetResult {
	expected := map[string]bool{}
	for _, rs := range runWide {
		if rs.Status == StatusNotRun {
			expected[rs.ID] = true
		}
	}
	tr := TargetResult{Status: TargetOK, Overlay: rep.Input.Overlay, Findings: rep.Findings, Groups: rep.Groups}
	for _, rs := range rep.Rules {
		if rs.Status == StatusNotRun && !expected[rs.ID] {
			tr.NotRun = append(tr.NotRun, RuleNotRun{ID: rs.ID, Reason: rs.Reason})
		}
	}
	return tr
}

// WorstSeverity returns the most severe finding's severity across targets
// and false when there are no findings.
func (r *MultiReport) WorstSeverity() (rules.Severity, bool) {
	s, err := rules.ParseSeverity(r.Summary.Worst)
	return s, err == nil
}

// WriteJSON writes the report as indented JSON.
func (r *MultiReport) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// WriteText renders the report for a terminal: one line per target, then
// each target's findings, then a totals line short enough for a CI log.
func (r *MultiReport) WriteText(w io.Writer, opts TextOptions) error {
	t := &textWriter{w: bufio.NewWriter(w), color: opts.Color}
	where := r.Input.Root
	if where == "" {
		where = "kubeconfig contexts"
	}
	header := fmt.Sprintf("k8s-doctor %s · %s mode · %s · %d %s", r.Tool.Version, r.Input.Mode, where, len(r.Targets), plural(len(r.Targets), "target", "targets"))
	if r.Input.Filter != "" {
		header += " matching " + r.Input.Filter
	}
	if r.Input.Changed != nil {
		header += fmt.Sprintf(" affected by %d changed %s", len(r.Input.Changed), plural(len(r.Input.Changed), "file", "files"))
		if r.Input.DiffBase != "" {
			header += " since " + r.Input.DiffBase
		}
	}
	t.printf("%s\n\n", t.style(bold, header))
	switch {
	case len(r.Targets) > 0:
	case r.Input.Changed != nil:
		t.printf("No target is affected by the %d changed %s.\n", len(r.Input.Changed), plural(len(r.Input.Changed), "file", "files"))
	default:
		t.printf("No targets found.\n")
	}

	// Columns are padded before styling, so color codes do not skew them.
	pathWidth, statusWidth := 0, len(TargetBuildFailed)
	for _, tr := range r.Targets {
		pathWidth = max(pathWidth, utf8.RuneCountInString(tr.Path))
		statusWidth = max(statusWidth, len(tr.Status))
	}
	for _, tr := range r.Targets {
		status := fmt.Sprintf("%-*s", statusWidth, tr.Status)
		t.printf("%s  %-*s  %s\n", t.style(statusStyle(tr.Status), status), pathWidth, tr.Path, t.targetLine(tr))
		if n := len(tr.SelectedBy); n > 0 {
			const shown = 3
			line := strings.Join(tr.SelectedBy[:min(n, shown)], ", ")
			if n > shown {
				line += fmt.Sprintf(" (+%d more)", n-shown)
			}
			t.printf("%s  %s\n", strings.Repeat(" ", statusWidth), t.style(dim, "changed: "+line))
		}
	}

	for _, tr := range r.Targets {
		if tr.Status != TargetOK || len(tr.Findings) == 0 {
			continue
		}
		name := tr.Path
		if len(tr.Applications) > 0 {
			name += " (" + strings.Join(tr.Applications, ", ") + ")"
		}
		t.printf("\n%s\n\n", t.style(bold, "== "+name))
		t.findings(tr.Groups, tr.Findings, opts)
	}

	t.printf("\n%s\n", r.totalsLine(t))
	t.notRun(r.Rules)
	return t.w.Flush()
}

// targetLine is the one-line outcome of a target.
func (t *textWriter) targetLine(tr TargetResult) string {
	switch tr.Status {
	case TargetOK:
		line := fmt.Sprintf("%d %s", len(tr.Findings), plural(len(tr.Findings), "finding", "findings"))
		var worst rules.Severity
		for _, f := range tr.Findings {
			worst = max(worst, f.Severity)
		}
		if worst.Valid() {
			line += " (worst " + t.style(severityStyle[worst], worst.String()) + ")"
		}
		if n := len(tr.NotRun); n > 0 {
			ids := make([]string, n)
			for i, r := range tr.NotRun {
				ids[i] = r.ID
			}
			line += " · " + t.style(yellow, fmt.Sprintf("%d %s did not run: %s", n, plural(n, "rule", "rules"), strings.Join(ids, ", ")))
		}
		return line
	case TargetBuildFailed:
		if tr.CausedBy != "" {
			return "caused by " + tr.CausedBy + ": " + oneLine(buildError(tr.CauseError), maxErrorLine)
		}
		return oneLine(buildError(tr.Error), maxErrorLine)
	}
	return tr.Error
}

func (r *MultiReport) totalsLine(t *textWriter) string {
	s := r.Summary
	line := fmt.Sprintf("%d %s", s.Targets, plural(s.Targets, "target", "targets"))
	if n := s.ByStatus[TargetBuildFailed]; n > 0 {
		line += " · " + t.style(red, fmt.Sprintf("%d build failed", n))
	}
	if n := s.ByStatus[TargetSkipped]; n > 0 {
		line += fmt.Sprintf(" · %d skipped", n)
	}
	if n := s.ByStatus[TargetAuthFailed] + s.ByStatus[TargetUnreachable] + s.ByStatus[TargetCollectFailed]; n > 0 {
		line += " · " + t.style(red, fmt.Sprintf("%d not collected", n))
	}
	line += fmt.Sprintf(" · %d %s", s.Total, plural(s.Total, "finding", "findings"))
	if parts := t.severityCounts(s.BySeverity); len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	return line
}

func statusStyle(status string) string {
	switch status {
	case TargetOK:
		return green
	case TargetBuildFailed, TargetAuthFailed, TargetUnreachable, TargetCollectFailed:
		return red
	}
	return dim
}

// maxErrorLine bounds a build error in the per-target line; the JSON report
// keeps the whole error.
const maxErrorLine = 200

// oneLine joins the lines of s with spaces. Past maxLen bytes it keeps the
// start and the end, which is where kustomize puts the root cause.
func oneLine(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	head := maxLen / 3
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	tail := len(s) - (maxLen - head)
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head] + " … " + s[tail:]
}

// buildError drops the "kustomize build <dir>: " prefix, since the target
// line already names the directory.
func buildError(err string) string {
	if rest, ok := strings.CutPrefix(err, "kustomize build "); ok {
		if _, msg, found := strings.Cut(rest, ": "); found {
			return msg
		}
	}
	return err
}
