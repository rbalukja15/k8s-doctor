package targets_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/targets"
)

func selected(t *testing.T, root string, changed ...string) map[string][]string {
	t.Helper()
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	abs := make([]string, len(changed))
	for i, c := range changed {
		abs[i] = filepath.Join(root, filepath.FromSlash(c))
	}
	out := map[string][]string{}
	for _, s := range targets.Select(root, res.Targets, abs) {
		out[strings.TrimPrefix(s.Path, "deployables/webshop/overlays/")] = s.Because
	}
	return out
}

// TestSelect is the #50 acceptance check on the GitOps fixture.
func TestSelect(t *testing.T) {
	for name, tc := range map[string]struct {
		changed []string
		want    map[string][]string
	}{
		"one tenant's patch": {
			[]string{"deployables/webshop/overlays/prod/tenant/acme/resources.yaml"},
			map[string][]string{"prod/tenant/acme": {"deployables/webshop/overlays/prod/tenant/acme/resources.yaml"}},
		},
		"shared component": {
			[]string{"components/ip-whitelist/kongplugin.yaml"},
			map[string][]string{
				"prod/tenant/acme":    {"components/ip-whitelist/kongplugin.yaml"},
				"prod/tenant/globex":  {"components/ip-whitelist/kongplugin.yaml"},
				"prod/tenant/initech": {"components/ip-whitelist/kongplugin.yaml"},
			},
		},
		"README": {[]string{"README.md"}, map[string][]string{}},
		"base": {
			[]string{"deployables/webshop/base/deployment.yaml"},
			map[string][]string{
				"prod/tenant/acme":    {"deployables/webshop/base/deployment.yaml"},
				"prod/tenant/globex":  {"deployables/webshop/base/deployment.yaml"},
				"prod/tenant/initech": {"deployables/webshop/base/deployment.yaml"},
				"staging":             {"deployables/webshop/base/deployment.yaml"},
			},
		},
		"shared patch outside the overlay": {
			[]string{"shared/patches/resources.yaml"},
			map[string][]string{"prod/tenant/initech": {"shared/patches/resources.yaml"}},
		},
		"generator config file": {
			[]string{"deployables/webshop/base/kustomizeconfig.yaml"},
			map[string][]string{
				"prod/tenant/acme": {"deployables/webshop/base/kustomizeconfig.yaml"}, "prod/tenant/globex": {"deployables/webshop/base/kustomizeconfig.yaml"},
				"prod/tenant/initech": {"deployables/webshop/base/kustomizeconfig.yaml"}, "staging": {"deployables/webshop/base/kustomizeconfig.yaml"},
			},
		},
		"an Application": {
			[]string{"applications/webshop/staging.yaml"},
			map[string][]string{"staging": {"applications/webshop/staging.yaml"}},
		},
		"a deleted file in a tenant": {
			[]string{"deployables/webshop/overlays/prod/tenant/globex/gone.yaml", "deployables/webshop/overlays/prod/tenant/globex/sealedsecret.yaml"},
			map[string][]string{"prod/tenant/globex": {"deployables/webshop/overlays/prod/tenant/globex/sealedsecret.yaml"}},
		},
	} {
		if got := selected(t, gitops, tc.changed...); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// TestSelectMissingReferencedFile: a deleted file that a kustomization
// still names selects the target, whose build will then fail.
func TestSelectMissingReferencedFile(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"app/kustomization.yaml": "resources: [cm.yaml, removed.yaml]\nconfigMapGenerator:\n  - name: x\n    files: [config=files/app.conf]\n    envs: [vars.env]\n",
		"app/cm.yaml":            "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n",
		"app/unrelated.txt":      "not read by the build\n",
	})
	for changed, want := range map[string]bool{"app/removed.yaml": true, "app/files/app.conf": true, "app/vars.env": true, "app/unrelated.txt": false, "app/kustomization.yaml": true} {
		got := selected(t, root, changed)
		if (len(got) == 1) != want {
			t.Errorf("%s: %v", changed, got)
		}
	}
}

// TestSelectDeletedFiles: a deleted file is no longer on disk, so a plain
// directory target and a referenced directory that is gone count as a
// whole, and a target whose kustomization cannot be read is still selected.
func TestSelectDeletedFiles(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"argo/apps.yaml": "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: plain}\nspec:\n  source: {path: plain}\n" +
			"---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: overlay}\nspec:\n  source: {path: overlay}\n" +
			"---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: broken}\nspec:\n  source: {path: broken}\n",
		"plain/keep.yaml":            "kind: ConfigMap\n",
		"overlay/kustomization.yaml": "resources: [./raw]\n",
		"broken/kustomization.yaml":  "resources: [\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range targets.Select(root, res.Targets, []string{
		filepath.Join(root, "plain/deleted.yaml"),
		filepath.Join(root, "overlay/raw/deleted.yaml"),
	}) {
		got[s.Path] = strings.Join(s.Because, ",")
		if s.Err != nil {
			got[s.Path] = "error"
		}
	}
	want := map[string]string{"plain": "plain/deleted.yaml", "overlay": "overlay/raw/deleted.yaml", "broken": "error"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestRelTo(t *testing.T) {
	root := filepath.FromSlash("/repo")
	for p, want := range map[string]string{"/repo/a/b.yaml": "a/b.yaml", "/repo/..hidden": "..hidden", "/other/x": "", "/repo": "."} {
		got, ok := targets.RelTo(root, filepath.FromSlash(p))
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q %v", p, got, ok)
		}
	}
}
