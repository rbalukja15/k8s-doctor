package targets_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/targets"
)

const gitops = "../../fixtures/e2e/gitops"

func paths(ts []targets.Target) []string {
	out := []string{}
	for _, t := range ts {
		out = append(out, t.Path)
	}
	return out
}

// TestDiscoverApplications is the first acceptance check: on the GitOps
// fixture, discovery returns exactly the overlays its Applications name.
func TestDiscoverApplications(t *testing.T) {
	res, err := targets.Discover(gitops)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"deployables/webshop/overlays/prod/tenant/acme",
		"deployables/webshop/overlays/prod/tenant/globex",
		"deployables/webshop/overlays/prod/tenant/initech",
		"deployables/webshop/overlays/staging",
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for _, tg := range res.Targets {
		if tg.Source != targets.SourceArgoCD || len(tg.Applications) != 1 || !strings.HasPrefix(tg.Applications[0], "webshop-") {
			t.Errorf("target %+v", tg)
		}
	}
	if len(res.Skipped) != 0 {
		t.Errorf("skipped %+v", res.Skipped)
	}
}

// copyGitops copies the GitOps fixture into a temp dir, leaving out the
// top-level entries in skip.
func copyGitops(t *testing.T, skip ...string) string {
	t.Helper()
	dir := gitops
	dst := t.TempDir()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		for _, s := range skip {
			if rel == s {
				return filepath.SkipDir
			}
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// TestDiscoverLeaves is the second acceptance check: without Applications,
// discovery returns the leaf overlays, not the bases, the prod layer the
// tenants build on, or the components.
func TestDiscoverLeaves(t *testing.T) {
	res, err := targets.Discover(copyGitops(t, "applications"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"deployables/webshop/overlays/prod/tenant/acme",
		"deployables/webshop/overlays/prod/tenant/globex",
		"deployables/webshop/overlays/prod/tenant/initech",
		"deployables/webshop/overlays/staging",
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for _, tg := range res.Targets {
		if tg.Source != targets.SourceLeaf || len(tg.Applications) != 0 {
			t.Errorf("target %+v", tg)
		}
	}
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const kustomization = "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [cm.yaml]\n"

// TestDiscoverSkips covers sources that are not local targets, and
// several Applications or sources on one path.
func TestDiscoverSkips(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"apps/kustomization.yaml": kustomization,
		"apps/cm.yaml":            "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n",
		"charts/web/Chart.yaml":   "apiVersion: v2\nname: web\nversion: 1.0.0\n",
		"argo/all.yaml": `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: b-app}
spec:
  sources:
    - {repoURL: https://git.example.com/gitops.git, path: apps}
    - {repoURL: https://git.example.com/gitops.git, ref: values}
    - {repoURL: https://charts.example.com, chart: redis, targetRevision: 1.0.0}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: a-app}
spec:
  source: {repoURL: https://git.example.com/gitops.git, path: ./apps/}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: c-local-chart}
spec:
  source: {repoURL: https://git.example.com/gitops.git, path: charts/web}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: d-other-repo}
spec:
  source: {repoURL: https://git.example.com/other.git, path: services/api}
---
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: e-escape}
spec:
  source: {repoURL: https://git.example.com/gitops.git, path: ../outside}
---
apiVersion: argoproj.io/v1alpha1
kind: AppProject
metadata: {name: shop}
spec: {}
`,
		"argo/broken.yaml": "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: [\n",
		"templates/x.yaml": "{{ .Values.notYAML }}: [\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []targets.Target{{Path: "apps", Source: targets.SourceArgoCD, Applications: []string{"a-app", "b-app"}, ApplicationFiles: []string{"argo/all.yaml"}}}
	if !reflect.DeepEqual(res.Targets, want) {
		t.Errorf("targets = %+v", res.Targets)
	}
	reasons := map[string]string{}
	for _, s := range res.Skipped {
		reasons[s.Application+"@"+s.File] = s.Reason
	}
	wantReasons := map[string]string{
		"b-app@argo/all.yaml":         "Helm chart from a chart repository",
		"c-local-chart@argo/all.yaml": "Helm chart",
		"d-other-repo@argo/all.yaml":  "path not found under the root (another repository?)",
		"e-escape@argo/all.yaml":      "path leaves the root",
	}
	for k, v := range wantReasons {
		if reasons[k] != v {
			t.Errorf("%s: reason %q, want %q", k, reasons[k], v)
		}
	}
	if r := reasons["@argo/broken.yaml"]; !strings.HasPrefix(r, "unreadable YAML") {
		t.Errorf("broken Application file: reason %q", r)
	}
	if len(res.Skipped) != len(wantReasons)+1 {
		t.Errorf("skipped %+v", res.Skipped)
	}
}

func TestDiscoverRemoteRefsAndNoKustomizations(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"base/kustomization.yaml":    kustomization,
		"base/cm.yaml":               "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n",
		"overlay/kustomization.yaml": "resources:\n  - ../base\n  - https://github.com/example/repo//deploy?ref=v1\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) {
		t.Errorf("targets = %v", got)
	}

	res, err = targets.Discover(t.TempDir())
	if err != nil || len(res.Targets) != 0 || res.Targets == nil {
		t.Errorf("empty root: %+v, %v", res, err)
	}
	if _, err := targets.Discover(filepath.Join(root, "base", "cm.yaml")); err == nil {
		t.Error("a file as root is not an error")
	}
}

func TestFilter(t *testing.T) {
	ts := []targets.Target{{Path: "d/web/overlays/prod/tenant/acme"}, {Path: "d/web/overlays/prod/tenant/globex"}, {Path: "d/web/overlays/staging"}}
	for glob, want := range map[string][]string{
		"":                           {"d/web/overlays/prod/tenant/acme", "d/web/overlays/prod/tenant/globex", "d/web/overlays/staging"},
		"d/*/overlays/prod/tenant/*": {"d/web/overlays/prod/tenant/acme", "d/web/overlays/prod/tenant/globex"},
		"*/staging":                  {},
		"d/web/overlays/staging/":    {"d/web/overlays/staging"},
		"./d/web/overlays/staging":   {"d/web/overlays/staging"},
	} {
		got, err := targets.Filter(ts, glob)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(paths(got), want) {
			t.Errorf("%q: %v, want %v", glob, paths(got), want)
		}
	}
	if _, err := targets.Filter(ts, "[a-"); err == nil {
		t.Error("bad pattern accepted")
	}
}

// TestLeavesDespiteArgoNoise: a template that mentions argoproj.io and a
// chart-only Application are reported, and the overlays are still found.
func TestLeavesDespiteArgoNoise(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"overlay/kustomization.yaml": kustomization,
		"chart/templates/app.yaml":   "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: {{ .Values.name }}}\n",
		"argo/cache.yaml":            "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: cache}\nspec:\n  source: {repoURL: https://charts.example.com, chart: redis}\n",
		"node_modules/x/app.yaml":    "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: vendored}\nspec:\n  source: {path: overlay}\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) || res.Targets[0].Source != targets.SourceLeaf {
		t.Errorf("targets = %+v", res.Targets)
	}
	if len(res.Skipped) != 2 || res.Skipped[0].File != "argo/cache.yaml" || !strings.HasPrefix(res.Skipped[1].Reason, "unreadable YAML") {
		t.Errorf("skipped = %+v", res.Skipped)
	}
}

// TestBrokenKustomizationIsSkipped: one kustomization that does not parse
// is reported, and every other one is still read.
func TestBrokenKustomizationIsSkipped(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"good/kustomization.yaml":   kustomization,
		"broken/kustomization.yaml": "resources: [\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"good"}) {
		t.Errorf("targets = %v", got)
	}
	want := targets.Skipped{Source: targets.SourceLeaf, File: "broken/kustomization.yaml", Path: "broken"}
	if len(res.Skipped) != 1 || !strings.HasPrefix(res.Skipped[0].Reason, "unreadable kustomization") {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	res.Skipped[0].Reason = ""
	if res.Skipped[0] != want {
		t.Errorf("skipped = %+v", res.Skipped[0])
	}
}

// TestBrokenOverlayWarnsAboutItsBase: the base of an overlay that does not
// parse looks unreferenced, so it is listed; the skip reason says why the
// list may be wrong.
func TestBrokenOverlayWarnsAboutItsBase(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"base/kustomization.yaml":          kustomization,
		"overlays/prod/kustomization.yaml": "resources: [../../base\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"base"}) {
		t.Errorf("targets = %v", got)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Path != "overlays/prod" || !strings.Contains(res.Skipped[0].Reason, "some of them may be listed as targets") {
		t.Errorf("skipped = %+v", res.Skipped)
	}
}

// TestMisshapenApplicationIsSkipped: an Application that parses as YAML
// but not into the expected shape is reported, not dropped.
func TestMisshapenApplicationIsSkipped(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"apps/kustomization.yaml": kustomization,
		"argo/apps.yaml": "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: good}\nspec:\n  source: {path: apps}\n" +
			"---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: odd}\nspec:\n  sources: {path: apps}\n" +
			"---\napiVersion: argoproj.io/v1alpha1\nkind: AppProject\nmetadata: {name: shop}\nspec: {sourceRepos: {a: b}}\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"apps"}) {
		t.Errorf("targets = %v", got)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Application != "odd" || !strings.HasPrefix(res.Skipped[0].Reason, "unreadable Application") {
		t.Errorf("skipped = %+v", res.Skipped)
	}
}

// TestSymlinks: a symlinked root is followed, a dangling symlink is
// reported without stopping discovery, and an Application path that leads
// out of the root through a symlink is skipped.
func TestSymlinks(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, map[string]string{"elsewhere/kustomization.yaml": kustomization})
	repo := t.TempDir()
	write(t, repo, map[string]string{"overlay/kustomization.yaml": kustomization})
	if err := os.Symlink(filepath.Join(repo, "missing.yaml"), filepath.Join(repo, "bad.yaml")); err != nil {
		t.Skip("symlinks not supported:", err)
	}
	link := filepath.Join(t.TempDir(), "gitops")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	res, err := targets.Discover(link)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) {
		t.Errorf("targets = %v", got)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].File != "bad.yaml" || !strings.HasPrefix(res.Skipped[0].Reason, "unreadable") {
		t.Errorf("skipped = %+v", res.Skipped)
	}

	if err := os.Symlink(filepath.Join(outside, "elsewhere"), filepath.Join(repo, "escape")); err != nil {
		t.Fatal(err)
	}
	write(t, outside, map[string]string{"apps.yaml": "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: planted}\nspec:\n  source: {path: overlay}\n"})
	if err := os.Symlink(filepath.Join(outside, "apps.yaml"), filepath.Join(repo, "planted.yaml")); err != nil {
		t.Fatal(err)
	}
	write(t, repo, map[string]string{
		"argo/apps.yaml": "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: in}\nspec:\n  source: {path: overlay}\n" +
			"---\napiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: out}\nspec:\n  source: {path: escape}\n",
	})
	res, err = targets.Discover(link)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) {
		t.Errorf("targets = %v", got)
	}
	if len(res.Targets) != 1 || strings.Join(res.Targets[0].Applications, ",") != "in" {
		t.Errorf("an Application in a symlinked file outside the root was read: %+v", res.Targets)
	}
	found, planted := false, false
	for _, s := range res.Skipped {
		if s.Application == "out" && strings.HasPrefix(s.Reason, "path leaves the root") {
			found = true
		}
		if s.File == "planted.yaml" && s.Reason == "symlink leaves the root" {
			planted = true
		}
	}
	if !found || !planted {
		t.Errorf("skipped = %+v", res.Skipped)
	}
}

// TestSymlinkedKustomizationFile: a kustomization file that links out of
// the root is not read, in leaf mode or through an Application.
func TestSymlinkedKustomizationFile(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, map[string]string{"kustomization.yaml": kustomization})
	root := t.TempDir()
	write(t, root, map[string]string{"overlay/kustomization.yaml": kustomization, "linked/deployment.yaml": "kind: Deployment\n"})
	if err := os.Symlink(filepath.Join(outside, "kustomization.yaml"), filepath.Join(root, "linked", "kustomization.yaml")); err != nil {
		t.Skip("symlinks not supported:", err)
	}
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) {
		t.Errorf("leaf targets = %v", got)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Path != "linked" || !strings.HasPrefix(res.Skipped[0].Reason, "symlink leaves the root;") {
		t.Errorf("leaf skipped = %+v", res.Skipped)
	}

	write(t, root, map[string]string{"apps.yaml": "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: linked}\nspec:\n  source: {path: linked}\n"})
	if res, err = targets.Discover(root); err != nil {
		t.Fatal(err)
	}
	if len(res.Targets) != 0 || !slices.ContainsFunc(res.Skipped, func(s targets.Skipped) bool {
		return s.Application == "linked" && strings.HasPrefix(s.Reason, "kustomization file leaves the root")
	}) {
		t.Errorf("argo: targets %+v, skipped %+v", res.Targets, res.Skipped)
	}
}

// TestSymlinkedBase: a reference through a symlinked folder matches the
// folder it points at, so the base is not listed as a leaf target.
func TestSymlinkedBase(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"shared/kustomization.yaml":  kustomization,
		"overlay/kustomization.yaml": "resources: [../link]\n",
	})
	if err := os.Symlink(filepath.Join(root, "shared"), filepath.Join(root, "link")); err != nil {
		t.Skip("symlinks not supported:", err)
	}
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) {
		t.Errorf("leaf targets = %v, want [overlay]", got)
	}
}

// TestIgnoredFolderReferences pins a known gap: hidden, vendor and
// node_modules folders are not walked, so a base used only from there is
// listed as a leaf target. docs/cli.md says so.
func TestIgnoredFolderReferences(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"base/kustomization.yaml":            kustomization,
		"vendor/overlay/kustomization.yaml":  "resources: [../../base]\n",
		".hidden/overlay/kustomization.yaml": "resources: [../../base]\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"base"}) {
		t.Errorf("leaf targets = %v, want [base]", got)
	}
}

func TestApplicationSetIsReported(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"overlay/kustomization.yaml": kustomization,
		"argo/set.yaml":              "apiVersion: argoproj.io/v1alpha1\nkind: ApplicationSet\nmetadata: {name: tenants}\nspec:\n  template:\n    spec:\n      source: {path: 'overlays/{{name}}'}\n",
		"argo/broken.yaml":           "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: [\n",
	})
	res, err := targets.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Targets); !reflect.DeepEqual(got, []string{"overlay"}) {
		t.Errorf("targets = %v", got)
	}
	if len(res.Skipped) != 2 {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	for _, s := range res.Skipped {
		if s.Source != targets.SourceArgoCD {
			t.Errorf("source %q: %+v", s.Source, s)
		}
	}
	if res.Skipped[1].Application != "tenants" || !strings.HasPrefix(res.Skipped[1].Reason, "ApplicationSet is not read") {
		t.Errorf("skipped = %+v", res.Skipped[1])
	}
}
