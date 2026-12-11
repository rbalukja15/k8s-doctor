package eval_test

import (
	"os"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/eval"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
)

// TestDocsMatchEval keeps the published tables honest: README.md and
// docs/evaluation.md must show what make eval measures now.
func TestDocsMatchEval(t *testing.T) {
	rep, err := eval.Run("../../fixtures", checks.Registry())
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	if err := rep.WriteMarkdown(&want); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../../README.md", "../../docs/evaluation.md"} {
		doc, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := eval.Generated(doc)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got != strings.TrimSpace(want.String()) {
			t.Errorf("%s is stale; run make eval-docs\n got:\n%s\nwant:\n%s", path, got, want.String())
		}
	}
}

func TestUpdateDoc(t *testing.T) {
	path := t.TempDir() + "/doc.md"
	if err := os.WriteFile(path, []byte("before\n"+eval.DocsStart+"\nold\n"+eval.DocsEnd+"\nafter\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := eval.UpdateDoc(path, "new"); err != nil {
		t.Fatal(err)
	}
	doc, _ := os.ReadFile(path)
	if got, _ := eval.Generated(doc); got != "new" || !strings.HasPrefix(string(doc), "before\n") || !strings.HasSuffix(string(doc), "after\n") {
		t.Errorf("doc:\n%s", doc)
	}
	if err := eval.UpdateDoc(t.TempDir()+"/missing.md", "x"); err == nil {
		t.Error("missing file accepted")
	}
	_ = os.WriteFile(path, []byte("no markers"), 0o600)
	if err := eval.UpdateDoc(path, "x"); err == nil {
		t.Error("file without markers accepted")
	}
	_ = os.WriteFile(path, []byte("before\n"+eval.DocsStart+"\nold\n"), 0o600)
	if err := eval.UpdateDoc(path, "x"); err == nil {
		t.Error("file without end marker accepted")
	}
	if doc, _ := os.ReadFile(path); !strings.Contains(string(doc), "old") {
		t.Errorf("file rewritten despite the error:\n%s", doc)
	}
}
