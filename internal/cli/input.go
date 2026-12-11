package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"slices"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// inputOptions selects what to analyze. check and snapshot share them.
type inputOptions struct {
	snapshotPath string
	cluster      bool
	kubeconfig   string
	// kubeContexts are the --context values; check collects several, one
	// target each (#53), and every other command takes one at most.
	kubeContexts listFlag
	allContexts  bool
	namespaces   listFlag
	skipSecrets  bool
	timeout      time.Duration
	manifests    string
	// loadRestrictor is --load-restrictor for kustomize builds.
	loadRestrictor string
	// inspectKeys are inspect.configMapKeys from the config file. The
	// snapshot command leaves them unset, so a written snapshot never
	// holds ConfigMap values.
	inspectKeys []string
	// allowSnapshot is false for the snapshot command, whose output a
	// snapshot file would merely copy.
	allowSnapshot bool
}

func (i *inputOptions) register(fs *flag.FlagSet, allowSnapshot bool) {
	i.allowSnapshot = allowSnapshot
	if allowSnapshot {
		fs.StringVar(&i.snapshotPath, "snapshot", "", "analyze a snapshot JSON file")
	}
	fs.BoolVar(&i.cluster, "cluster", false, "read a live cluster, read-only (see deploy/rbac for the minimal ClusterRole)")
	fs.StringVar(&i.kubeconfig, "kubeconfig", "", "kubeconfig for --cluster (default $KUBECONFIG or ~/.kube/config)")
	if allowSnapshot {
		fs.Var(&i.kubeContexts, "context", "kubeconfig context for --cluster (default: current context); repeatable or comma-separated, several write a v2 report with one target per context")
		fs.BoolVar(&i.allContexts, "all-contexts", false, "with --cluster, check every context of the kubeconfig, one target each (v2 report)")
	} else {
		fs.Var(&i.kubeContexts, "context", "kubeconfig context for --cluster (default: current context)")
	}
	fs.Var(&i.namespaces, "namespace", "namespaces for --cluster (repeatable, comma-separated; default all but system namespaces)")
	fs.BoolVar(&i.skipSecrets, "skip-secrets", false, "with --cluster, do not list Secrets, so the identity needs no access to them")
	fs.DurationVar(&i.timeout, "timeout", 2*time.Minute, "time limit for collecting from the cluster")
	fs.StringVar(&i.manifests, "manifests", "", "read a folder of plain manifests, or a kustomize overlay built in-process")
	fs.StringVar(&i.loadRestrictor, "load-restrictor", collector.LoadRootOnly, "kustomize load restrictor: rootOnly (files only in or below the overlay) or none")
}

func (i *inputOptions) clusterFlagsSet() bool {
	return i.kubeconfig != "" || len(i.kubeContexts) > 0 || i.allContexts || len(i.namespaces) > 0 || i.skipSecrets
}

// multiContext reports whether the run covers several distinct contexts;
// --context a,a is a single-context run.
func (i *inputOptions) multiContext() bool {
	return len(slices.Compact(slices.Sorted(slices.Values(i.kubeContexts)))) > 1 || i.allContexts
}

// collectContext reads one context ("" is the current one).
func (i *inputOptions) collectContext(name string) (*snapshot.Snapshot, error) {
	opts := collector.ClusterOptions{Kubeconfig: i.kubeconfig, Context: name, Namespaces: i.namespaces, SkipSecrets: i.skipSecrets}
	clients, err := collector.NewClients(opts)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), i.timeout)
	defer cancel()
	// client-go starts exec credential plugins without the request's
	// context, so a plugin waiting for a login would outlive --timeout.
	// Stop waiting at the deadline and leave the collection behind.
	type result struct {
		snap *snapshot.Snapshot
		err  error
	}
	done := make(chan result, 1)
	go func() {
		snap, err := collector.Cluster(ctx, clients, opts)
		done <- result{snap, err}
	}()
	select {
	case r := <-done:
		return r.snap, r.err
	case <-ctx.Done():
		// Both may be ready at once; a finished read wins.
		select {
		case r := <-done:
			return r.snap, r.err
		default:
			return nil, ctx.Err()
		}
	}
}

func contextLabel(name string) string {
	if name == "" {
		return "(current)"
	}
	return name
}

func (i *inputOptions) load() (*snapshot.Snapshot, error) {
	n := 0
	for _, set := range []bool{i.snapshotPath != "", i.cluster, i.manifests != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		if i.allowSnapshot {
			return nil, fmt.Errorf("%w: exactly one of --snapshot, --cluster or --manifests is required", errUsage)
		}
		return nil, fmt.Errorf("%w: exactly one of --cluster or --manifests is required", errUsage)
	}
	if !i.cluster && i.clusterFlagsSet() {
		return nil, fmt.Errorf("%w: --kubeconfig, --context, --all-contexts, --namespace and --skip-secrets only apply to --cluster", errUsage)
	}
	if i.multiContext() {
		// check runs these itself; snapshot writes one cluster.
		return nil, fmt.Errorf("%w: one --context at most here; check takes several", errUsage)
	}
	lr, err := collector.ParseLoadRestrictor(i.loadRestrictor)
	if err != nil {
		return nil, fmt.Errorf("%w: --load-restrictor: %w", errUsage, err)
	}
	if i.manifests == "" && lr != collector.LoadRootOnly {
		return nil, fmt.Errorf("%w: --load-restrictor only applies to --manifests and --root", errUsage)
	}
	switch {
	case i.cluster:
		name := ""
		if len(i.kubeContexts) > 0 { // all the same name, or multiContext would be set
			name = i.kubeContexts[0]
		}
		snap, err := i.collectContext(name)
		if err != nil {
			if class, msg := collector.DescribeError(contextLabel(name), err); class != collector.FailureOther {
				return nil, errors.New(msg)
			}
		}
		return snap, err
	case i.manifests != "":
		return collector.ManifestsWith(i.manifests, collector.ManifestOptions{LoadRestrictor: i.loadRestrictor, InspectKeys: i.inspectKeys})
	default:
		return snapshot.Load(i.snapshotPath)
	}
}
