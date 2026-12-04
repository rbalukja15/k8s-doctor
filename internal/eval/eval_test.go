package eval_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/eval"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
)

func TestCounts(t *testing.T) {
	c := eval.Counts{TP: 3, FP: 1, FN: 2}
	if c.Precision() != 0.75 || c.Recall() != 0.6 {
		t.Errorf("precision %v, recall %v", c.Precision(), c.Recall())
	}
	if z := (eval.Counts{}); z.Precision() != 1 || z.Recall() != 1 {
		t.Errorf("empty counts: precision %v, recall %v", z.Precision(), z.Recall())
	}
}

// The shipped fixtures all pass, so eval must report no mismatches, cover
// every category including drift, and be the same on every run.
func TestRunShippedFixtures(t *testing.T) {
	rep, err := eval.Run("../../fixtures", checks.Registry())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Mismatches) != 0 || rep.Total.FP != 0 || rep.Total.FN != 0 || rep.Total.TP == 0 {
		t.Errorf("total %+v, mismatches %+v", rep.Total, rep.Mismatches)
	}
	cats := map[string]eval.Category{}
	for _, c := range rep.Categories {
		cats[c.Name] = c
		if c.Rules == 0 || c.Fixtures == 0 {
			t.Errorf("category %s has %d rules and %d fixtures", c.Name, c.Rules, c.Fixtures)
		}
	}
	if d := cats["drift"]; d.TP == 0 {
		t.Errorf("drift category %+v: want drift fixtures scored", d)
	}
	if rep.Quiet == 0 {
		t.Error("no clean or near-miss fixtures counted")
	}
	var a, b bytes.Buffer
	if err := rep.WriteText(&a); err != nil {
		t.Fatal(err)
	}
	again, err := eval.Run("../../fixtures", checks.Registry())
	if err != nil {
		t.Fatal(err)
	}
	if err := again.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	if a.String() != b.String() {
		t.Errorf("output differs between runs:\n%s\n%s", a.String(), b.String())
	}
}

// A positive fixture with one wrong expectation gives one false negative
// and one false positive; the same input labeled clean is a noisy fixture.
func TestRunCountsMismatches(t *testing.T) {
	snap, err := os.ReadFile("../../fixtures/pdb-missing/positive/snapshot.json")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(dir, expected string) {
		d := filepath.Join(root, dir)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "snapshot.json"), snap, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "expected.yaml"), []byte(expected), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("wrong", `description: "one expectation names the wrong resource"
kind: positive
rules: [pdb-missing]
findings:
  - {rule: pdb-missing, resource: Deployment/shop/web, field: spec.selector}
  - {rule: pdb-missing, resource: StatefulSet/shop/cache, field: spec.selector}
  - {rule: pdb-missing, resource: Deployment/shop/nope, field: spec.selector}
`)
	write("mislabeled", `description: "a positive input labeled clean"
kind: near-miss
rules: [pdb-missing]
findings: []
`)
	rep, err := eval.Run(root, checks.Registry())
	if err != nil {
		t.Fatal(err)
	}
	// The counts depend on the copied pdb-missing/positive snapshot giving
	// exactly web, cache and search.
	// wrong: 2 TP, 1 FN (nope), 1 FP (search). mislabeled: 3 FP.
	if rep.Total != (eval.Counts{TP: 2, FP: 4, FN: 1}) {
		t.Errorf("total %+v", rep.Total)
	}
	if rep.Quiet != 1 || rep.Noisy != 1 || rep.FalsePositiveRate() != 1 {
		t.Errorf("quiet %d, noisy %d", rep.Quiet, rep.Noisy)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"falsePositiveRate":1`, `"name":"availability"`, `"precision":0.3333333333333333`, `"recall":0.6666666666666666`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("JSON lacks %s:\n%s", want, raw)
		}
	}
	var out bytes.Buffer
	if err := rep.WriteText(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"wrong: missing pdb-missing on Deployment/shop/nope", "mislabeled: unexpected pdb-missing", "availability"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
}
