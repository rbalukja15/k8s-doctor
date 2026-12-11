package cli_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/cli"
	"github.com/rbalukja15/k8s-doctor/internal/report"
)

const patchApp = "../patch/testdata/app"

func TestPatches(t *testing.T) {
	schemas := "../../.cache/schemas/v1.31.0-standalone-strict"
	if _, err := os.Stat(schemas); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("schemas missing in CI: %v", err)
		}
		t.Skip("Kubernetes schemas not fetched; run make schemas")
	}
	code, out, errOut := run("check", "--manifests", patchApp, "--patches", "--schemas", schemas, "--format", "json")
	if code != cli.ExitFindingCrit {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	var r report.Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	patched := 0
	for _, f := range r.Findings {
		if f.Patch != nil {
			patched++
			if f.Patch.Diff == "" || (f.Patch.Action != report.PatchModify && f.Patch.Action != report.PatchCreate) {
				t.Errorf("%s: patch %+v", f.RuleID, f.Patch)
			}
		}
		if f.RuleID == "image-tag-mutable" && f.Patch != nil {
			t.Error("image-tag-mutable has no template")
		}
	}
	if patched == 0 {
		t.Fatal("no patches in the report")
	}
	if code, out, _ := run("check", "--manifests", patchApp, "--color", "never"); code != cli.ExitFindingCrit || strings.Contains(out, "Suggested patch") {
		t.Error("patches appear without --patches")
	}
}

func TestPatchesFlagErrors(t *testing.T) {
	if code, _, errOut := run("check", "--snapshot", clean, "--patches"); code != cli.ExitUsage || !strings.Contains(errOut, "--patches needs --manifests") {
		t.Errorf("--patches with --snapshot: code %d, stderr %q", code, errOut)
	}
	code, _, errOut := run("check", "--manifests", patchApp, "--patches", "--schemas", t.TempDir()+"/none")
	if code != cli.ExitError || !strings.Contains(errOut, "make schemas") {
		t.Errorf("missing schemas: code %d, stderr %q", code, errOut)
	}
}

// TestPatchesLoadRestrictor: --patches builds the overlay again for its
// documents, with the same --load-restrictor as the check.
func TestPatchesLoadRestrictor(t *testing.T) {
	schemas := "../../.cache/schemas/v1.31.0-standalone-strict"
	if _, err := os.Stat(schemas); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("schemas missing in CI: %v", err)
		}
		t.Skip("Kubernetes schemas not fetched; run make schemas")
	}
	initech := gitopsRoot + "/deployables/webshop/overlays/prod/tenant/initech"
	code, _, errOut := run("check", "--manifests", initech, "--patches", "--schemas", schemas, "--load-restrictor", "none")
	if code == cli.ExitError || code == cli.ExitUsage || strings.Contains(errOut, "kustomize build") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}
