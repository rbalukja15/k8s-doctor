package cli

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/report"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
	"github.com/rbalukja15/k8s-doctor/internal/targets"
	"github.com/rbalukja15/k8s-doctor/internal/version"
)

// rootConflicts rejects flags that do not apply to --root, or that it does
// not support yet.
func (o *checkOptions) rootConflicts() error {
	in := o.input
	switch {
	case in.snapshotPath != "" || in.cluster || in.manifests != "":
		return fmt.Errorf("%w: --root cannot be combined with --snapshot, --cluster or --manifests", errUsage)
	case in.kubeconfig != "" || in.kubeContext != "" || len(in.namespaces) > 0 || in.skipSecrets:
		return fmt.Errorf("%w: --kubeconfig, --context, --namespace and --skip-secrets only apply to --cluster", errUsage)
	case o.format == "html":
		return fmt.Errorf("%w: --root supports --format text or json; html is single-input for now", errUsage)
	case o.llm:
		return fmt.Errorf("%w: --llm is not supported with --root yet", errUsage)
	case o.patches:
		return fmt.Errorf("%w: --patches is not supported with --root yet", errUsage)
	}
	return nil
}

// runCheckRoot checks every target discovered under --root and writes a v2
// report. A target that fails to build is a result, not an error: every
// other target is still checked.
func runCheckRoot(o *checkOptions, env Env) (int, error) {
	if err := o.rootConflicts(); err != nil {
		return 0, err
	}
	failOn, err := parseFailOn(o.failOn)
	if err != nil {
		return 0, err
	}
	loadRestrictor, err := collector.ParseLoadRestrictor(o.input.loadRestrictor)
	if err != nil {
		return 0, fmt.Errorf("%w: --load-restrictor: %w", errUsage, err)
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
	if err := applyRuleFlags(cfg, o.enable, o.disable); err != nil {
		return 0, err
	}
	reg := checks.Registry()
	engine, err := rules.NewEngine(reg, cfg)
	if err != nil {
		return 0, err
	}

	disc, err := targets.Discover(o.root)
	if err != nil {
		return 0, err
	}
	found, err := targets.Filter(disc.Targets, o.targets)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errUsage, err)
	}

	// Rule statuses depend on the config and the mode, so an empty
	// manifest snapshot gives the list for the run. A rule that fails on
	// one target's objects is kept on that target as notRun.
	empty := &snapshot.Snapshot{SchemaVersion: snapshot.SchemaVersion, Mode: snapshot.ModeManifest}
	ruleStatuses := report.Build(empty, reg, engine, engine.Run(empty), report.Options{}).Rules

	build := func(t targets.Target) collector.ManifestOptions {
		lr := loadRestrictor
		if v, ok := cfg.Kustomize.LoadRestrictorFor(t.Path); ok {
			lr = v
		}
		return collector.ManifestOptions{LoadRestrictor: lr}
	}
	results := checkTargets(o.root, found, build, reg, engine, ruleStatuses)
	for _, s := range disc.Skipped {
		if tr := skippedResult(s); targets.Match(o.targets, tr.Path) {
			results = append(results, tr)
		}
	}
	if o.targets != "" && len(results) == 0 && len(disc.Targets)+len(disc.Skipped) > 0 {
		// A typo here would otherwise check nothing and pass.
		fmt.Fprintf(env.Stderr, "warning: --targets %q matches none of the %d targets (\"*\" does not cross \"/\"); run k8s-doctor targets --root %s to list them\n",
			o.targets, len(disc.Targets), o.root)
	}

	rep := report.NewMulti(version.Version, time.Now(),
		report.MultiInput{Mode: snapshot.ModeManifest, Root: o.root, Filter: o.targets},
		results, ruleStatuses)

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

	if n := rep.Summary.ByStatus[report.TargetBuildFailed]; n > 0 {
		if o.failOnBuildError {
			fmt.Fprintf(env.Stderr, "check: %d %s failed to build\n", n, plural(n, "target", "targets"))
			return ExitError, nil
		}
		// Say it on stderr too, so a CI log that only shows the exit code
		// and stderr does not read a run that checked nothing as green.
		fmt.Fprintf(env.Stderr, "warning: %d %s failed to build and %s not checked; --fail-on-build-error makes this fail the run\n",
			n, plural(n, "target", "targets"), plural(n, "was", "were"))
	}
	worst, ok := rep.WorstSeverity()
	if !ok || failOn == 0 || worst < failOn {
		return ExitOK, nil
	}
	return ExitCodeFor(worst), nil
}

// checkTargets builds and checks each target in turn. kustomize builds
// cannot run concurrently (see collector.buildMu) and they are the slow
// part, so a worker pool would buy little.
func checkTargets(root string, ts []targets.Target, build func(targets.Target) collector.ManifestOptions, reg *rules.Registry, engine *rules.Engine, runWide []report.RuleStatus) []report.TargetResult {
	results := make([]report.TargetResult, len(ts))
	builds := &targets.Builds{}
	for i, t := range ts {
		results[i] = checkTarget(root, t, build(t), reg, engine, runWide, builds)
	}
	return results
}

func checkTarget(root string, t targets.Target, opts collector.ManifestOptions, reg *rules.Registry, engine *rules.Engine, runWide []report.RuleStatus, builds *targets.Builds) report.TargetResult {
	tr := report.TargetResult{Status: report.TargetOK}
	snap, err := collector.ManifestsWith(filepath.Join(root, filepath.FromSlash(t.Path)), opts)
	if err != nil {
		tr.Status, tr.Error = report.TargetBuildFailed, err.Error()
		if cause, causeErr := targets.Cause(root, filepath.Join(root, filepath.FromSlash(t.Path)), opts, builds); causeErr != nil {
			tr.CausedBy, tr.CauseError = cause, causeErr.Error()
		}
	} else {
		res := engine.Run(snap)
		rules.ScopeIDs(res.Findings, t.Path)
		tr = report.TargetFrom(report.Build(snap, reg, engine, res, report.Options{
			Groups: correlate.Groups(snap, res.Findings),
		}), runWide)
	}
	tr.Path, tr.Source, tr.Applications = t.Path, t.Source, t.Applications
	return tr
}

func skippedResult(s targets.Skipped) report.TargetResult {
	tr := report.TargetResult{Path: targets.CleanPath(s.Path), Source: s.Source, Status: report.TargetSkipped, Error: s.Reason}
	if s.Path == "" {
		tr.Path = s.File
	}
	if s.Application != "" {
		tr.Applications = []string{s.Application}
	}
	return tr
}
