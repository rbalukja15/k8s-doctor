package cli

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/report"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
	"github.com/rbalukja15/k8s-doctor/internal/version"
)

// contextConflicts rejects flags a multi-context run does not support.
func (o *checkOptions) contextConflicts() error {
	in := o.input
	switch {
	case in.snapshotPath != "" || in.manifests != "":
		return fmt.Errorf("%w: several contexts (--context a,b or --all-contexts) need --cluster, not --snapshot or --manifests", errUsage)
	case in.allContexts && len(in.kubeContexts) > 0:
		return fmt.Errorf("%w: --context and --all-contexts cannot be combined", errUsage)
	case in.loadRestrictor != collector.LoadRootOnly:
		return fmt.Errorf("%w: --load-restrictor only applies to --manifests and --root", errUsage)
	case o.format == "html":
		return fmt.Errorf("%w: several contexts support --format text or json; html is single-input for now", errUsage)
	case o.llm:
		return fmt.Errorf("%w: --llm is not supported with several contexts yet", errUsage)
	case o.patches:
		return fmt.Errorf("%w: --patches is not supported with several contexts; only manifests can be patched", errUsage)
	}
	return nil
}

// runCheckContexts checks several kubeconfig contexts, one v2 target each.
// The contexts are collected at the same time and independently: one
// whose credentials expired or whose API server is down is a result, and
// every other context is still checked.
func runCheckContexts(o *checkOptions, env Env) (int, error) {
	if err := o.contextConflicts(); err != nil {
		return 0, err
	}
	failOn, err := parseFailOn(o.failOn)
	if err != nil {
		return 0, err
	}
	if err := checkFormat(o.format); err != nil {
		return 0, err
	}
	color, err := useColor(o.color, env)
	if err != nil {
		return 0, err
	}
	cfg, err := loadConfig(o.configPath)
	if err != nil {
		return 0, err
	}
	if len(cfg.Inspect.ConfigMapKeys) > 0 || len(cfg.Inspect.ConfigMaps) > 0 {
		fmt.Fprintln(env.Stderr, "warning: inspect (configMapKeys, configMaps) is not read in cluster mode yet; the snapshot holds no ConfigMap values")
	}
	if err := applyRuleFlags(cfg, o.enable, o.disable); err != nil {
		return 0, err
	}
	reg := checks.Registry()
	engine, err := rules.NewEngine(reg, cfg)
	if err != nil {
		return 0, err
	}

	names := slices.Compact(slices.Sorted(slices.Values(o.input.kubeContexts)))
	if o.input.allContexts {
		if names, err = collector.KubeContexts(o.input.kubeconfig); err != nil {
			return 0, err
		}
		if len(names) == 0 {
			return 0, fmt.Errorf("--all-contexts: the kubeconfig has no contexts")
		}
	}

	empty := &snapshot.Snapshot{SchemaVersion: snapshot.SchemaVersion, Mode: snapshot.ModeCluster}
	ruleStatuses := report.Build(empty, reg, engine, engine.Run(empty), report.Options{}).Rules

	// Collection is network-bound, so contexts are read in parallel. The
	// rules run right after each collection, one context at a time (the
	// mutex), so a snapshot is dropped as soon as its target is built and
	// memory stays bounded by the slots, not by the number of contexts.
	results := make([]report.TargetResult, len(names))
	var rulesMu sync.Mutex
	// At most maxParallelContexts at a time, to bound memory and API load.
	// Contexts that need an interactive login (device code, browser) may
	// still prompt at the same time; log in to those first. A plugin that
	// never returns is cut off at --timeout (see collectContext).
	slots := make(chan struct{}, maxParallelContexts)
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			snap, err := o.input.collectContext(name)
			if err != nil {
				class, msg := collector.DescribeError(name, err)
				results[i] = report.TargetResult{Status: contextStatus(class), Error: msg}
				return
			}
			rulesMu.Lock()
			defer rulesMu.Unlock()
			res := engine.Run(snap)
			rules.ScopeIDs(res.Findings, name)
			results[i] = report.TargetFrom(report.Build(snap, reg, engine, res, report.Options{
				Groups: correlate.Groups(snap, res.Findings),
			}), ruleStatuses)
		}()
	}
	wg.Wait()
	for i, name := range names {
		results[i].Path, results[i].Source = name, "context"
	}

	rep := report.NewMulti(version.Version, time.Now(), report.MultiInput{Mode: snapshot.ModeCluster, Contexts: names}, results, ruleStatuses)
	if o.reportPath != "" {
		if err := writeJSONFile(rep.WriteJSON, o.reportPath); err != nil {
			return 0, err
		}
	}
	if o.format == "json" {
		err = rep.WriteJSON(env.Stdout)
	} else {
		err = rep.WriteText(env.Stdout, report.TextOptions{Color: color, Explain: o.explain})
	}
	if err != nil {
		return 0, err
	}

	// A context that was not read is a failed run, whatever the others
	// found: a CI job must not pass on a cluster nobody looked at.
	failed := 0
	for _, tr := range rep.Targets {
		if report.CollectFailed(tr.Status) {
			fmt.Fprintln(env.Stderr, "check: "+tr.Error)
			failed++
		}
	}
	if failed > 0 {
		fmt.Fprintf(env.Stderr, "check: %d of %d %s not collected\n", failed, len(names), plural(len(names), "context", "contexts"))
		return ExitError, nil
	}
	worst, ok := rep.WorstSeverity()
	if !ok || failOn == 0 || worst < failOn {
		return ExitOK, nil
	}
	return ExitCodeFor(worst), nil
}

const maxParallelContexts = 4

func contextStatus(class string) string {
	switch class {
	case collector.FailureAuth:
		return report.TargetAuthFailed
	case collector.FailureUnreachable:
		return report.TargetUnreachable
	}
	return report.TargetCollectFailed
}
