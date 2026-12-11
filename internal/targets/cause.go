package targets

import (
	"path/filepath"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// Builds remembers which directories build on their own, so a broken
// shared layer under many failing targets is built once per run, not once
// per target. The zero value is ready to use; it is not safe for
// concurrent use.
type Builds struct {
	errs map[string]error
}

func (b *Builds) build(dir string, opts collector.ManifestOptions) error {
	key := opts.LoadRestrictor + "\x00" + dir
	if err, ok := b.errs[key]; ok {
		return err
	}
	_, err := collector.DocumentsWith(dir, opts)
	if b.errs == nil {
		b.errs = map[string]error{}
	}
	b.errs[key] = err
	return err
}

// Cause finds the deepest kustomization under a failing target that fails
// to build on its own (#40). A parent overlay that includes every tenant
// fails as a whole when one tenant is broken, and kustomize's error does
// not always say which. Cause builds each local directory the
// kustomization lists in resources and bases and follows the first one
// that fails, until it reaches a kustomization whose children all build.
//
// Components are not tried: a component patches resources its parent
// provides, so it often fails on its own for no fault of its own, and
// blaming it would hide the real error. The parent's error names a broken
// component anyway.
//
// Each child is built with the target's options, not with a config entry
// of its own: inside the target's build the child is loaded under the
// target's load restrictor, so that is the build that has to be
// reproduced to find out why the target fails.
//
// It returns that directory relative to root with its own build error, or
// "" when every child of dir builds, so dir itself is the cause. builds
// may be nil.
func Cause(root, dir string, opts collector.ManifestOptions, builds *Builds) (string, error) {
	if builds == nil {
		builds = &Builds{}
	}
	seen := map[string]bool{}
	cur := filepath.Clean(dir)
	var curErr error
	for {
		seen[cur] = true
		child, childErr := failingChild(cur, opts, seen, builds)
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
func failingChild(dir string, opts collector.ManifestOptions, seen map[string]bool, builds *Builds) (string, error) {
	k, err := readRefs(dir)
	if err != nil {
		return "", nil
	}
	for _, ref := range k.Includes {
		if isRemote(ref) {
			continue
		}
		child := filepath.Clean(filepath.Join(dir, filepath.FromSlash(ref)))
		if seen[child] || !isDir(child) || !isKustomization(child) {
			continue
		}
		if c, err := readRefs(child); err == nil && c.Component {
			continue
		}
		if err := builds.build(child, opts); err != nil {
			return child, err
		}
	}
	return "", nil
}
