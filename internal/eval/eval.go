// Package eval measures detection quality over the labeled fixtures:
// precision and recall per rule category, and the false-positive rate on
// fixtures that should stay quiet. Run runs offline; RunFaithfulness is the
// opt-in LLM half (make eval-llm).
package eval

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"text/tabwriter"

	"github.com/rbalukja15/k8s-doctor/internal/drift"
	"github.com/rbalukja15/k8s-doctor/internal/fixtures"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
)

// Counts are matched (true positive), unexpected (false positive) and
// missing (false negative) findings.
type Counts struct {
	TP int `json:"tp"`
	FP int `json:"fp"`
	FN int `json:"fn"`
}

func (c *Counts) add(o Counts) {
	c.TP += o.TP
	c.FP += o.FP
	c.FN += o.FN
}

// MarshalJSON adds precision and recall to the counts, so JSON readers
// get the same numbers as the text report.
func (c Counts) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		TP        int     `json:"tp"`
		FP        int     `json:"fp"`
		FN        int     `json:"fn"`
		Precision float64 `json:"precision"`
		Recall    float64 `json:"recall"`
	}{c.TP, c.FP, c.FN, c.Precision(), c.Recall()})
}

// Precision is TP / (TP + FP), or 1 when nothing was reported.
func (c Counts) Precision() float64 {
	if c.TP+c.FP == 0 {
		return 1
	}
	return float64(c.TP) / float64(c.TP+c.FP)
}

// Recall is TP / (TP + FN), or 1 when nothing was expected.
func (c Counts) Recall() float64 {
	if c.TP+c.FN == 0 {
		return 1
	}
	return float64(c.TP) / float64(c.TP+c.FN)
}

// Category is the result for one rule category.
type Category struct {
	Name     string `json:"name"`
	Rules    int    `json:"rules"`
	Fixtures int    `json:"fixtures"`
	Counts
}

// MarshalJSON keeps the category's own fields, which the embedded
// Counts.MarshalJSON would otherwise replace.
func (c Category) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name      string  `json:"name"`
		Rules     int     `json:"rules"`
		Fixtures  int     `json:"fixtures"`
		TP        int     `json:"tp"`
		FP        int     `json:"fp"`
		FN        int     `json:"fn"`
		Precision float64 `json:"precision"`
		Recall    float64 `json:"recall"`
	}{c.Name, c.Rules, c.Fixtures, c.TP, c.FP, c.FN, c.Precision(), c.Recall()})
}

// Mismatch is one finding that did not match its fixture.
type Mismatch struct {
	Fixture string    `json:"fixture"`
	Kind    string    `json:"kind"` // "missing" or "unexpected"
	Key     rules.Key `json:"key"`
}

// Report is the outcome of an eval run.
type Report struct {
	Categories []Category `json:"categories"`
	Total      Counts     `json:"total"`
	// Quiet counts clean and near-miss fixtures, and Noisy those of them
	// with at least one unexpected finding.
	Quiet int `json:"quiet"`
	Noisy int `json:"noisy"`
	// FPRate is FalsePositiveRate, for JSON readers.
	FPRate     float64    `json:"falsePositiveRate"`
	Mismatches []Mismatch `json:"mismatches"`
}

// FalsePositiveRate is the share of clean and near-miss fixtures with at
// least one unexpected finding.
func (r *Report) FalsePositiveRate() float64 {
	if r.Quiet == 0 {
		return 0
	}
	return float64(r.Noisy) / float64(r.Quiet)
}

type run struct {
	cats map[string]*Category
	// seen records, per category, the fixtures that cover it.
	seen map[string]map[string]bool
	rep  Report
}

func (x *run) category(name string) *Category {
	c, ok := x.cats[name]
	if !ok {
		c = &Category{Name: name}
		x.cats[name] = c
		x.seen[name] = map[string]bool{}
	}
	return c
}

// record scores one fixture: expected findings, the diff against actual
// findings, and the category of each rule ID.
func (x *run) record(name, kind string, expected []fixtures.ExpectedFinding, d fixtures.Diff, categoryOf func(string) string) {
	missing := map[rules.Key]bool{}
	for _, k := range d.Missing {
		missing[k] = true
	}
	touch := func(rule string, c Counts) {
		cat := categoryOf(rule)
		x.category(cat).add(c)
		x.rep.Total.add(c)
	}
	for _, ef := range expected {
		if missing[ef.Key()] {
			touch(ef.Rule, Counts{FN: 1})
			x.rep.Mismatches = append(x.rep.Mismatches, Mismatch{Fixture: name, Kind: "missing", Key: ef.Key()})
		} else {
			touch(ef.Rule, Counts{TP: 1})
		}
	}
	for _, k := range d.Unexpected {
		touch(k.RuleID, Counts{FP: 1})
		x.rep.Mismatches = append(x.rep.Mismatches, Mismatch{Fixture: name, Kind: "unexpected", Key: k})
	}
	if kind == fixtures.KindClean || kind == fixtures.KindNearMiss {
		x.rep.Quiet++
		if len(d.Unexpected) > 0 {
			x.rep.Noisy++
		}
	}
}

// Run evaluates the built-in rules in reg over every rule fixture under
// root, and drift over every drift fixture. End-to-end layouts are left to
// their own test.
func Run(root string, reg *rules.Registry) (*Report, error) {
	engine, err := rules.NewEngine(reg, nil)
	if err != nil {
		return nil, err
	}
	x := &run{cats: map[string]*Category{}, seen: map[string]map[string]bool{}}
	for _, r := range reg.All() {
		x.category(r.Category()).Rules++
	}
	x.category(drift.Category).Rules += len(drift.Rules())
	ruleCategory := func(id string) string {
		if r, ok := reg.Get(id); ok {
			return r.Category()
		}
		return "unknown"
	}

	all, err := fixtures.Discover(root)
	if err != nil {
		return nil, err
	}
	for _, f := range all {
		if err := f.Validate(reg); err != nil {
			return nil, err
		}
		snap, err := f.Snapshot()
		if err != nil {
			return nil, fmt.Errorf("fixture %s: %w", f.Name, err)
		}
		for _, r := range reg.All() {
			if f.InScope(r.ID()) {
				x.seen[r.Category()][f.Name] = true
			}
		}
		e, err := f.Engine(reg, engine)
		if err != nil {
			return nil, err
		}
		x.record(f.Name, f.Expected.Kind, f.Expected.Findings, f.Compare(e.Run(snap)), ruleCategory)
	}

	dfs, err := fixtures.DiscoverDrift(root)
	if err != nil {
		return nil, err
	}
	for _, f := range dfs {
		if err := f.Validate(); err != nil {
			return nil, err
		}
		got, err := f.Run()
		if err != nil {
			return nil, fmt.Errorf("fixture %s: %w", f.Name, err)
		}
		x.seen[drift.Category][f.Name] = true
		x.record(f.Name, f.Expected.Kind, f.Expected.Findings, f.Compare(got), func(string) string { return drift.Category })
	}

	for name, c := range x.cats {
		c.Fixtures = len(x.seen[name])
		x.rep.Categories = append(x.rep.Categories, *c)
	}
	sort.Slice(x.rep.Categories, func(i, j int) bool { return x.rep.Categories[i].Name < x.rep.Categories[j].Name })
	x.rep.FPRate = x.rep.FalsePositiveRate()
	if x.rep.Mismatches == nil {
		x.rep.Mismatches = []Mismatch{}
	}
	return &x.rep, nil
}

// WriteText prints the report as a table, then any mismatches.
func (r *Report) WriteText(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CATEGORY\tRULES\tFIXTURES\tTP\tFP\tFN\tPRECISION\tRECALL")
	row := func(name string, rules, fixtures any, c Counts) {
		fmt.Fprintf(tw, "%s\t%v\t%v\t%d\t%d\t%d\t%.2f\t%.2f\n", name, rules, fixtures, c.TP, c.FP, c.FN, c.Precision(), c.Recall())
	}
	for _, c := range r.Categories {
		row(c.Name, c.Rules, c.Fixtures, c.Counts)
	}
	row("total", "", "", r.Total)
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nFalse-positive rate on clean and near-miss fixtures: %.2f (%d of %d with an unexpected finding)\n",
		r.FalsePositiveRate(), r.Noisy, r.Quiet)
	for _, m := range r.Mismatches {
		fmt.Fprintf(w, "%s: %s %s on %s at %s\n", m.Fixture, m.Kind, m.Key.RuleID, m.Key.Resource, m.Key.FieldPath)
	}
	_, err := fmt.Fprintln(w)
	return err
}
