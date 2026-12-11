// Package targets finds the kustomize targets in a GitOps repository: the
// directories that actually get deployed, which are the ones worth checking.
//
// Argo CD Applications are the most reliable list, so they win when the
// repository has any. Without them, every kustomization that no other
// kustomization references is a target (a leaf overlay).
package targets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// How a target was found.
const (
	SourceArgoCD = "argocd"
	SourceLeaf   = "leaf"
)

// Target is one directory to build and check.
type Target struct {
	// Path is relative to the root, with forward slashes.
	Path string `json:"path"`
	// Source is argocd or leaf.
	Source string `json:"source"`
	// Applications are the Argo CD Applications that deploy Path, sorted.
	Applications []string `json:"applications,omitempty"`
	// ApplicationFiles are the files those Applications are in, relative
	// to the root, sorted.
	ApplicationFiles []string `json:"applicationFiles,omitempty"`
}

// Skipped is an Application source that is not a local target, or a file
// discovery could not read.
type Skipped struct {
	// Source is argocd for an Application, leaf for a kustomization.
	Source      string `json:"source"`
	Application string `json:"application,omitempty"`
	// File is the manifest the Application was read from, or the
	// unreadable kustomization, relative to the root.
	File   string `json:"file"`
	Path   string `json:"path,omitempty"`
	Reason string `json:"reason"`
}

// Result is the outcome of discovery.
type Result struct {
	Root    string    `json:"root"`
	Targets []Target  `json:"targets"`
	Skipped []Skipped `json:"skipped"`
}

// Discover finds the targets under root.
func Discover(root string) (Result, error) {
	info, err := os.Stat(root)
	if err != nil {
		return Result{}, err
	}
	if !info.IsDir() {
		return Result{}, fmt.Errorf("%s is not a directory", root)
	}
	res := Result{Root: root, Targets: []Target{}, Skipped: []Skipped{}}
	// WalkDir does not follow a symlink at the root, so resolve it first;
	// paths are reported relative to the resolved root.
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return Result{}, err
	}
	var kustomizations []string
	var apps []app
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			// One unreadable entry (a dangling symlink, a file without
			// read permission) is reported, not fatal.
			res.Skipped = append(res.Skipped, Skipped{File: relPath(root, p), Reason: "unreadable: " + err.Error()})
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			if k := collector.KustomizationFile(p); k != "" {
				// A kustomization file that is a symlink out of the root
				// is not read, as for Application files.
				if f := filepath.Join(p, k); !within(root, f) {
					res.Skipped = append(res.Skipped, Skipped{Source: SourceLeaf, File: relPath(root, f), Path: relPath(root, p), Reason: "symlink leaves the root; the folders it uses are not known, so some of them may be listed as targets"})
				} else {
					kustomizations = append(kustomizations, p)
				}
			}
			return nil
		}
		// A kustomization file is never an Application; its directory was
		// handled above.
		if !isManifest(p) || collector.KustomizationFile(filepath.Dir(p)) == d.Name() {
			return nil
		}
		// WalkDir does not follow symlinked directories, but opening a
		// symlinked file would: one that points out of the root is not
		// part of the repository.
		if _, err := filepath.EvalSymlinks(p); err == nil && d.Type()&fs.ModeSymlink != 0 && !within(root, p) {
			res.Skipped = append(res.Skipped, Skipped{File: relPath(root, p), Reason: "symlink leaves the root"})
			return nil
		}
		found, skipped := readApplications(root, p)
		apps = append(apps, found...)
		res.Skipped = append(res.Skipped, skipped...)
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	// Only an Application with a path makes this an Argo CD repository; a
	// file that merely mentions argoproj.io, or a chart-only Application,
	// must not hide the overlays.
	if len(apps) > 0 {
		res.Targets, res.Skipped = fromApplications(root, apps, res.Skipped)
	} else {
		var skipped []Skipped
		res.Targets, skipped = leafKustomizations(root, kustomizations)
		res.Skipped = append(res.Skipped, skipped...)
	}
	sortSkipped(res.Skipped)
	return res, nil
}

func sortSkipped(s []Skipped) {
	sort.SliceStable(s, func(i, j int) bool {
		if s[i].File != s[j].File {
			return s[i].File < s[j].File
		}
		return s[i].Application < s[j].Application
	})
}

// Filter keeps the targets whose path matches glob, in path.Match syntax
// with forward slashes; "*" does not cross a slash. An empty glob keeps all.
func Filter(ts []Target, glob string) ([]Target, error) {
	if glob == "" {
		return ts, nil
	}
	if _, err := path.Match(glob, ""); err != nil {
		return nil, fmt.Errorf("bad --targets pattern %q: %w", glob, err)
	}
	out := []Target{}
	for _, t := range ts {
		if Match(glob, t.Path) {
			out = append(out, t)
		}
	}
	return out, nil
}

// Match reports whether a target path matches a --targets pattern. An
// empty pattern matches everything. Both are cleaned first, so "./apps/*"
// and "apps/*/" mean "apps/*", and "./apps/x" and "/apps/x" match like
// "apps/x".
func Match(glob, p string) bool {
	if glob == "" {
		return true
	}
	ok, _ := path.Match(path.Clean(filepath.ToSlash(glob)), CleanPath(p))
	return ok
}

// CleanPath normalizes a path from an Application to the form targets
// use: forward slashes, no leading "/" or "./".
func CleanPath(p string) string {
	return path.Clean(strings.TrimPrefix(filepath.ToSlash(p), "/"))
}

func isManifest(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".yaml", ".yml", ".json":
		return true
	}
	return false
}

// app is one source of one Application.
type app struct {
	name, file, path string
}

// objectHead is the type and name of a Kubernetes object.
type objectHead struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name string `json:"name"`
	} `json:"metadata"`
}

// application is the part of an Argo CD Application that discovery reads.
type application struct {
	objectHead
	Spec struct {
		Source  *appSource  `json:"source"`
		Sources []appSource `json:"sources"`
	} `json:"spec"`
}

type appSource struct {
	RepoURL string `json:"repoURL"`
	Path    string `json:"path"`
	Chart   string `json:"chart"`
	Ref     string `json:"ref"`
}

// readApplications returns the sources of every Argo CD Application in one
// file. A file that does not parse is not an error, since a repository
// holds templates and other YAML that is not Kubernetes; but one that
// mentions argoproj.io is reported, so a broken Application is not
// silently dropped.
func readApplications(root, file string) ([]app, []Skipped) {
	rel := relPath(root, file)
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, []Skipped{{File: rel, Reason: "unreadable: " + err.Error()}}
	}
	if !bytes.Contains(data, []byte("argoproj.io")) {
		return nil, nil
	}
	docs, err := collector.SplitDocuments(data)
	if err != nil {
		return nil, []Skipped{{Source: SourceArgoCD, File: rel, Reason: "unreadable YAML: " + err.Error()}}
	}
	var apps []app
	var skipped []Skipped
	for _, doc := range docs {
		var a application
		if err := json.Unmarshal(doc, &a); err != nil {
			// A document that is an Application but not of the shape
			// expected (spec.sources a map, a numeric path) is reported:
			// its targets would otherwise go missing without a word.
			var head objectHead
			if json.Unmarshal(doc, &head) == nil && head.Kind == "Application" && strings.HasPrefix(head.APIVersion, "argoproj.io/") {
				skipped = append(skipped, Skipped{Source: SourceArgoCD, Application: head.Metadata.Name, File: rel, Reason: "unreadable Application: " + err.Error()})
			}
			continue
		}
		if !strings.HasPrefix(a.APIVersion, "argoproj.io/") {
			continue
		}
		if a.Kind == "ApplicationSet" {
			skipped = append(skipped, Skipped{
				Source: SourceArgoCD, Application: a.Metadata.Name, File: rel,
				Reason: "ApplicationSet is not read; check its overlays with --manifests or name them in Applications",
			})
			continue
		}
		if a.Kind != "Application" {
			continue
		}
		sources := a.Spec.Sources
		if a.Spec.Source != nil {
			sources = append([]appSource{*a.Spec.Source}, sources...)
		}
		if len(sources) == 0 {
			skipped = append(skipped, Skipped{Source: SourceArgoCD, Application: a.Metadata.Name, File: rel, Reason: "no source"})
		}
		for _, s := range sources {
			switch {
			case s.Chart != "":
				skipped = append(skipped, Skipped{Source: SourceArgoCD, Application: a.Metadata.Name, File: rel, Path: s.Chart, Reason: "Helm chart from a chart repository"})
			case s.Path == "" && s.Ref != "":
				// A ref-only source supplies values files to another
				// source; it deploys nothing itself.
			case s.Path == "":
				skipped = append(skipped, Skipped{Source: SourceArgoCD, Application: a.Metadata.Name, File: rel, Reason: "source has no path"})
			default:
				apps = append(apps, app{name: a.Metadata.Name, file: rel, path: s.Path})
			}
		}
	}
	return apps, skipped
}

// fromApplications turns Application sources into targets. Paths are
// relative to the repository root. A path that leaves the root or does not
// exist under it is taken to belong to another repository; a directory
// with a Chart.yaml and no kustomization is a Helm chart.
func fromApplications(root string, apps []app, skipped []Skipped) ([]Target, []Skipped) {
	byPath := map[string]*Target{}
	for _, a := range apps {
		clean := CleanPath(a.path)
		dir := filepath.Join(root, filepath.FromSlash(clean))
		reason := ""
		switch {
		case clean == ".." || strings.HasPrefix(clean, "../"):
			reason = "path leaves the root"
		case !isDir(dir):
			reason = "path not found under the root (another repository?)"
		case !within(root, dir):
			reason = "path leaves the root (through a symlink)"
		case isKustomization(dir) && !within(root, filepath.Join(dir, collector.KustomizationFile(dir))):
			reason = "kustomization file leaves the root (through a symlink)"
		case !isKustomization(dir) && exists(filepath.Join(dir, "Chart.yaml")):
			reason = "Helm chart"
		}
		if reason != "" {
			skipped = append(skipped, Skipped{Source: SourceArgoCD, Application: a.name, File: a.file, Path: a.path, Reason: reason})
			continue
		}
		t, ok := byPath[clean]
		if !ok {
			t = &Target{Path: clean, Source: SourceArgoCD}
			byPath[clean] = t
		}
		if a.name != "" && !slices.Contains(t.Applications, a.name) {
			t.Applications = append(t.Applications, a.name)
		}
		if !slices.Contains(t.ApplicationFiles, a.file) {
			t.ApplicationFiles = append(t.ApplicationFiles, a.file)
		}
	}
	targets := make([]Target, 0, len(byPath))
	for _, t := range byPath {
		sort.Strings(t.Applications)
		sort.Strings(t.ApplicationFiles)
		targets = append(targets, *t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Path < targets[j].Path })
	return targets, skipped
}

// leafKustomizations returns every kustomization under root that no other
// one references through resources, components or bases. Components are
// never targets: they cannot be built on their own. A kustomization that
// does not parse is skipped with the reason, and the rest are still read.
func leafKustomizations(root string, dirs []string) ([]Target, []Skipped) {
	referenced := map[string]bool{}
	component := map[string]bool{}
	unreadable := map[string]bool{}
	var skipped []Skipped
	for _, dir := range dirs {
		k, err := readRefs(dir)
		if err != nil {
			unreadable[dir] = true
			skipped = append(skipped, Skipped{
				Source: SourceLeaf, File: relPath(root, filepath.Join(dir, collector.KustomizationFile(dir))),
				Path: relPath(root, dir), Reason: "unreadable kustomization: " + err.Error() +
					"; the folders it uses are not known, so some of them may be listed as targets",
			})
			continue
		}
		if k.Component {
			component[dir] = true
		}
		for _, ref := range k.Refs {
			if isRemote(ref) {
				continue
			}
			referenced[realPath(filepath.Join(dir, filepath.FromSlash(ref)))] = true
		}
	}
	targets := []Target{}
	for _, dir := range dirs {
		if referenced[realPath(dir)] || component[dir] || unreadable[dir] {
			continue
		}
		targets = append(targets, Target{Path: relPath(root, dir), Source: SourceLeaf})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Path < targets[j].Path })
	return targets, skipped
}

// isRemote reports whether a kustomization reference is a URL rather than
// a local path.
func isRemote(ref string) bool {
	return strings.Contains(ref, "://") || strings.HasPrefix(ref, "git@") ||
		strings.HasPrefix(ref, "github.com/") || strings.HasPrefix(ref, "gitlab.com/")
}

func relPath(root, p string) string {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isKustomization(dir string) bool { return collector.KustomizationFile(dir) != "" }

// refs is what discovery needs from a kustomization.
type refs struct {
	Component bool
	// Refs are the resources, bases and components entries.
	Refs []string
	// Includes are the resources and bases entries, which Cause follows.
	Includes []string
}

func readRefs(dir string) (refs, error) {
	file := filepath.Join(dir, collector.KustomizationFile(dir))
	data, err := os.ReadFile(file)
	if err != nil {
		return refs{}, err
	}
	var k struct {
		Kind       string   `json:"kind"`
		Resources  []string `json:"resources"`
		Components []string `json:"components"`
		Bases      []string `json:"bases"`
	}
	if err := yaml.Unmarshal(data, &k); err != nil {
		return refs{}, fmt.Errorf("%s: %w", file, err)
	}
	return refs{
		Component: k.Kind == "Component",
		Refs:      slices.Concat(k.Resources, k.Bases, k.Components),
		Includes:  slices.Concat(k.Resources, k.Bases),
	}, nil
}

// within reports whether dir, with symlinks resolved, is root or below it.
// root is already resolved.
// realPath resolves symlinks so a reference through a symlinked folder
// matches the walked folder it points at. A path that does not resolve
// is used as written.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func within(root, dir string) bool {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, real)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
