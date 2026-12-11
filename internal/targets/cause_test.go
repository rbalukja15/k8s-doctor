package targets_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/targets"
)

// allTenants copies the GitOps fixture and adds a parent overlay that
// includes the acme and globex tenants.
func allTenants(t *testing.T) (root, parent string) {
	t.Helper()
	root = copyTree(t, gitops, "applications")
	write(t, root, map[string]string{
		"deployables/webshop/overlays/prod/all/kustomization.yaml": "resources:\n  - ../tenant/acme\n  - ../tenant/globex\n",
	})
	return root, filepath.Join(root, "deployables/webshop/overlays/prod/all")
}

// TestCause is the #40 acceptance check: with one tenant's file removed,
// the parent overlay's cause is that tenant.
func TestCause(t *testing.T) {
	root, parent := allTenants(t)
	if _, err := collector.Documents(parent); err != nil {
		t.Fatalf("the parent overlay should build: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "deployables/webshop/overlays/prod/tenant/globex/sealedsecret.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := collector.Documents(parent); err == nil {
		t.Fatal("the parent overlay still builds")
	}
	cause, err := targets.Cause(root, parent, collector.ManifestOptions{})
	if cause != "deployables/webshop/overlays/prod/tenant/globex" || err == nil || !strings.Contains(err.Error(), "sealedsecret.yaml") {
		t.Errorf("cause %q, err %v", cause, err)
	}
}

// TestCauseDeepest follows the failure down: a break in the shared prod
// layer is reported there, not at the tenant that includes it.
func TestCauseDeepest(t *testing.T) {
	root, parent := allTenants(t)
	if err := os.Remove(filepath.Join(root, "deployables/webshop/overlays/prod/common/hpa.yaml")); err != nil {
		t.Fatal(err)
	}
	cause, err := targets.Cause(root, parent, collector.ManifestOptions{})
	if cause != "deployables/webshop/overlays/prod/common" || err == nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}

// TestCauseIsTargetItself: when every child builds, the target's own
// files are the problem and there is no deeper cause.
func TestCauseIsTargetItself(t *testing.T) {
	root := copyTree(t, gitops, "applications")
	acme := filepath.Join(root, "deployables/webshop/overlays/prod/tenant/acme")
	if err := os.Remove(filepath.Join(acme, "sealedsecret.yaml")); err != nil {
		t.Fatal(err)
	}
	if cause, err := targets.Cause(root, acme, collector.ManifestOptions{}); cause != "" || err != nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}
