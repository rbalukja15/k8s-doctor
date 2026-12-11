package targets

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// kustomizationFiles is what a kustomization can read, beyond its own file.
type kustomizationFiles struct {
	Resources             []string `json:"resources"`
	Components            []string `json:"components"`
	Bases                 []string `json:"bases"`
	Crds                  []string `json:"crds"`
	Configurations        []string `json:"configurations"`
	Generators            []string `json:"generators"`
	Transformers          []string `json:"transformers"`
	Validators            []string `json:"validators"`
	PatchesStrategicMerge []string `json:"patchesStrategicMerge"`
	Patches               []struct {
		Path string `json:"path"`
	} `json:"patches"`
	PatchesJSON6902 []struct {
		Path string `json:"path"`
	} `json:"patchesJson6902"`
	Replacements []struct {
		Path string `json:"path"`
	} `json:"replacements"`
	ConfigMapGenerator []generatorFiles `json:"configMapGenerator"`
	SecretGenerator    []generatorFiles `json:"secretGenerator"`
	OpenAPI            struct {
		Path string `json:"path"`
	} `json:"openapi"`
}

type generatorFiles struct {
	Files []string `json:"files"`
	Envs  []string `json:"envs"`
	Env   string   `json:"env"`
}

// DepSet is what a target's build reads: files, and directories whose
// every file counts.
type DepSet struct {
	files map[string]bool
	dirs  []string
}

// Has reports whether a change to the canonical path p can change the
// target's build: p is one of its files, or lies under one of its
// directories. A file deleted from a directory is no longer on disk, so a
// directory counts as a whole.
func (d DepSet) Has(p string) bool {
	if d.files[p] {
		return true
	}
	for _, dir := range d.dirs {
		if strings.HasPrefix(p, dir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// Deps returns what a target's build reads, as canonical absolute paths:
// its kustomization files, the resources, patches, generator inputs and
// other files they name, and the kustomizations and components it
// includes, followed to any depth. A directory without a kustomization,
// the target itself included, counts as a whole, and so does a named path
// that no longer exists, since it may have been a directory. Remote
// references are skipped: a change in another repository is not a changed
// path here.
func Deps(root string, t Target) (DepSet, error) {
	deps := DepSet{files: map[string]bool{}}
	dir := filepath.Join(root, filepath.FromSlash(t.Path))
	if err := addDir(dir, &deps, map[string]bool{}); err != nil {
		return DepSet{}, err
	}
	return deps, nil
}

// addDir adds a kustomization's files, or every file of a plain directory.
func addDir(dir string, deps *DepSet, seen map[string]bool) error {
	dir = Canon(dir)
	if seen[dir] {
		return nil
	}
	seen[dir] = true
	kfile := collector.KustomizationFile(dir)
	if kfile == "" {
		deps.dirs = append(deps.dirs, dir)
		return nil
	}
	path := filepath.Join(dir, kfile)
	deps.files[Canon(path)] = true
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var k kustomizationFiles
	if err := yaml.Unmarshal(data, &k); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var refs []string
	refs = append(refs, k.Resources...)
	refs = append(refs, k.Components...)
	refs = append(refs, k.Bases...)
	refs = append(refs, k.Crds...)
	refs = append(refs, k.Configurations...)
	refs = append(refs, k.Generators...)
	refs = append(refs, k.Transformers...)
	refs = append(refs, k.Validators...)
	for _, p := range k.PatchesStrategicMerge {
		if !strings.Contains(p, "\n") { // otherwise an inline patch
			refs = append(refs, p)
		}
	}
	for _, p := range k.Patches {
		refs = append(refs, p.Path)
	}
	for _, p := range k.PatchesJSON6902 {
		refs = append(refs, p.Path)
	}
	for _, r := range k.Replacements {
		refs = append(refs, r.Path)
	}
	refs = append(refs, k.OpenAPI.Path)
	for _, g := range append(k.ConfigMapGenerator, k.SecretGenerator...) {
		for _, f := range g.Files {
			if _, file, ok := strings.Cut(f, "="); ok {
				f = file // key=path
			}
			refs = append(refs, f)
		}
		refs = append(refs, g.Envs...)
		refs = append(refs, g.Env)
	}
	for _, ref := range refs {
		if ref == "" || isRemote(ref) || strings.Contains(ref, "\n") {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(ref))
		if isDir(p) {
			if err := addDir(p, deps, seen); err != nil {
				return err
			}
			continue
		}
		// A missing path is still a dependency: deleting it is a change
		// that breaks the build. It may have been a directory, whose
		// deleted files are the changed paths.
		c := Canon(p)
		deps.files[c] = true
		if _, err := os.Lstat(p); err != nil {
			deps.dirs = append(deps.dirs, c)
		}
	}
	return nil
}

// Canon returns an absolute path with symlinks resolved as far as the path
// exists, so a deleted file still compares equal to its old location.
func Canon(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(parent, filepath.Base(abs))
	}
	return abs
}

// Selection is a target picked because changed files reach it.
type Selection struct {
	Target
	// Because are the changed files that reach the target, relative to
	// the root. It is empty for a target whose build files cannot be
	// read: such a target is always selected, so a broken overlay is
	// never silently left out, and its build reports the error.
	Because []string
}

// Select returns the targets that changed files reach, in the order of ts.
// changed are paths relative to the working directory, or absolute. A
// changed Application file selects the targets it names.
func Select(root string, ts []Target, changed []string) []Selection {
	changedSet := map[string]string{}
	for _, c := range changed {
		changedSet[Canon(c)] = c
	}
	rootCanon := Canon(root)
	rel := func(abs, given string) string {
		if r, ok := RelTo(rootCanon, abs); ok {
			return r
		}
		// A file above the root reaches a target through a ../
		// reference; show it the same way, not as a machine path.
		if r, err := filepath.Rel(rootCanon, abs); err == nil {
			return filepath.ToSlash(r)
		}
		return filepath.ToSlash(given)
	}
	var out []Selection
	for _, t := range ts {
		var because []string
		for _, f := range t.ApplicationFiles {
			abs := Canon(filepath.Join(root, filepath.FromSlash(f)))
			if given, ok := changedSet[abs]; ok {
				because = append(because, rel(abs, given))
			}
		}
		deps, err := Deps(root, t)
		for abs, given := range changedSet {
			if deps.Has(abs) {
				because = append(because, rel(abs, given))
			}
		}
		if len(because) == 0 && err == nil {
			continue
		}
		sort.Strings(because)
		out = append(out, Selection{Target: t, Because: slices.Compact(because)})
	}
	return out
}

// RelTo returns p relative to root with forward slashes, and false when p
// is not inside root. Both must be absolute.
func RelTo(root, p string) (string, bool) {
	r, err := filepath.Rel(root, p)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(r), true
}
