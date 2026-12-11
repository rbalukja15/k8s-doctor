package targets

import (
	"path/filepath"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// Cause finds the deepest kustomization under a failing target that fails
// to build on its own (#40). A parent overlay that includes every tenant
// fails as a whole when one tenant is broken, and kustomize's error does
// not always say which. Cause builds each local directory the
// kustomization lists in resources and bases, then components, and follows
// the first one that fails, until it reaches a kustomization whose
// children all build. Resources come first so a broken tenant is found
// before a component that might not build without its parent.
//
// It returns that directory relative to root with its own build error, or
// "" when every child of dir builds, so dir itself is the cause.
func Cause(root, dir string, opts collector.ManifestOptions) (string, error) {
	seen := map[string]bool{}
	cur := filepath.Clean(dir)
	var curErr error
	for {
		seen[cur] = true
		child, childErr := failingChild(cur, opts, seen)
		if childErr == nil {
			break
		}
		cur, curErr = child, childErr
	}
	if curErr == nil {
		return "", nil
	}
	return relPath(root, cur), curErr
}

// failingChild returns the first local kustomization dir lists that fails
// to build alone, with its error, or a nil error when none fails.
func failingChild(dir string, opts collector.ManifestOptions, seen map[string]bool) (string, error) {
	k, err := readRefs(dir)
	if err != nil {
		return "", nil
	}
	for _, ref := range k.Refs {
		if isRemote(ref) {
			continue
		}
		child := filepath.Clean(filepath.Join(dir, filepath.FromSlash(ref)))
		if seen[child] || !isDir(child) || !isKustomization(child) {
			continue
		}
		if _, err := collector.DocumentsWith(child, opts); err != nil {
			return child, err
		}
	}
	return "", nil
}
