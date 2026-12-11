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
	root = copyGitops(t, "applications")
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
	cause, err := targets.Cause(root, parent, collector.ManifestOptions{}, nil)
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
	cause, err := targets.Cause(root, parent, collector.ManifestOptions{}, nil)
	if cause != "deployables/webshop/overlays/prod/common" || err == nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}

// TestCauseIsTargetItself: when every child builds, the target's own
// files are the problem and there is no deeper cause.
func TestCauseIsTargetItself(t *testing.T) {
	root := copyGitops(t, "applications")
	acme := filepath.Join(root, "deployables/webshop/overlays/prod/tenant/acme")
	if err := os.Remove(filepath.Join(acme, "sealedsecret.yaml")); err != nil {
		t.Fatal(err)
	}
	if cause, err := targets.Cause(root, acme, collector.ManifestOptions{}, nil); cause != "" || err != nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}

// TestCauseSkipsComponents: a parent with a broken file of its own and a
// component that cannot build alone is its own cause; the component is not
// blamed.
func TestCauseSkipsComponents(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"app/kustomization.yaml": "resources: [cm.yaml, missing.yaml]\ncomponents: [../comp]\n",
		"app/cm.yaml":            "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web}\n",
		// The patch needs the parent's ConfigMap, so the component fails
		// on its own.
		"comp/kustomization.yaml": "apiVersion: kustomize.config.k8s.io/v1alpha1\nkind: Component\npatches:\n  - path: patch.yaml\n",
		"comp/patch.yaml":         "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web}\ndata: {a: b}\n",
	})
	if _, err := collector.Documents(filepath.Join(root, "comp")); err == nil {
		t.Skip("this kustomize version builds the component alone")
	}
	if cause, err := targets.Cause(root, filepath.Join(root, "app"), collector.ManifestOptions{}, nil); cause != "" || err != nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}

// TestCauseBuildsSharedChildOnce: two targets over one broken layer build
// it once.
func TestCauseBuildsSharedChildOnce(t *testing.T) {
	root, _ := allTenants(t)
	if err := os.Remove(filepath.Join(root, "deployables/webshop/overlays/prod/common/hpa.yaml")); err != nil {
		t.Fatal(err)
	}
	builds := &targets.Builds{}
	for _, tenant := range []string{"acme", "globex"} {
		cause, err := targets.Cause(root, filepath.Join(root, "deployables/webshop/overlays/prod/tenant", tenant), collector.ManifestOptions{}, builds)
		if cause != "deployables/webshop/overlays/prod/common" || err == nil {
			t.Errorf("%s: cause %q, err %v", tenant, cause, err)
		}
	}
	if n := targets.BuildCount(builds); n != 2 { // common, then base below it
		t.Errorf("%d builds, want 2", n)
	}
}

// TestCauseUnreadableChild: a child whose kustomization does not parse
// fails its own build, so it is named with its own error; its children
// are not searched.
func TestCauseUnreadableChild(t *testing.T) {
	root, parent := allTenants(t)
	write(t, root, map[string]string{
		"deployables/webshop/overlays/prod/tenant/globex/kustomization.yaml": "resources: [\n",
	})
	cause, err := targets.Cause(root, parent, collector.ManifestOptions{}, nil)
	if cause != "deployables/webshop/overlays/prod/tenant/globex" || err == nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}

// TestCauseBuildsKeyedByRestrictor: a child that only builds under none
// fails under rootOnly; one shared Builds must not reuse that failure for
// a none run.
func TestCauseBuildsKeyedByRestrictor(t *testing.T) {
	root := copyGitops(t, "applications")
	write(t, root, map[string]string{
		"deployables/webshop/overlays/prod/with-initech/kustomization.yaml": "resources:\n  - ../tenant/initech\n",
	})
	parent := filepath.Join(root, "deployables/webshop/overlays/prod/with-initech")
	builds := &targets.Builds{}
	cause, err := targets.Cause(root, parent, collector.ManifestOptions{LoadRestrictor: collector.LoadRootOnly}, builds)
	if cause != "deployables/webshop/overlays/prod/tenant/initech" || err == nil {
		t.Fatalf("rootOnly: cause %q, err %v", cause, err)
	}
	if cause, err := targets.Cause(root, parent, collector.ManifestOptions{LoadRestrictor: collector.LoadNone}, builds); cause != "" || err != nil {
		t.Errorf("none: cause %q, err %v", cause, err)
	}
}

// TestCauseCycle: kustomizations that include each other do not loop.
// kustomize rejects the cycle, so both fail, and the walk stops at the
// first directory it has already seen.
func TestCauseCycle(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"a/kustomization.yaml": "resources: [../b]\n",
		"b/kustomization.yaml": "resources: [../a]\n",
	})
	cause, err := targets.Cause(root, filepath.Join(root, "a"), collector.ManifestOptions{}, nil)
	if cause != "b" || err == nil {
		t.Errorf("cause %q, err %v", cause, err)
	}
}
