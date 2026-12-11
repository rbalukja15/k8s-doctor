package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/drift"
	"github.com/rbalukja15/k8s-doctor/internal/report"
	"github.com/rbalukja15/k8s-doctor/internal/version"
)

const driftUsage = `Usage: k8s-doctor drift --base <dir> --target <dir> [flags]

Compare two kustomize overlays of the same application, such as two
environments or two tenants, and report what differs beyond the expected
differences in the drift section of the config (see docs/drift.md).
Findings point at objects in the target, except an object missing from
the target, which points at the base object.

Exit codes are the same as for check, but --fail-on defaults to medium,
so an object missing from one overlay fails the run.

Env var and ConfigMap or Secret values are not collected, so only a name
one overlay lacks is drift, not a different value.

Flags:
`

type driftOptions struct {
	base, target string
	configPath   string
	format       string
	reportPath   string
	failOn       string
	color        string
	explain      bool
	loadRestrict string
}

func driftCmd(args []string, env Env) int {
	var o driftOptions
	fs := flag.NewFlagSet("drift", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.Usage = func() {
		fmt.Fprint(env.Stderr, driftUsage)
		fs.PrintDefaults()
	}
	fs.StringVar(&o.base, "base", "", "the overlay to compare against (a kustomize directory)")
	fs.StringVar(&o.target, "target", "", "the overlay to check (a kustomize directory)")
	fs.StringVar(&o.configPath, "config", "", "config file (default ./.k8s-doctor.yaml if present)")
	fs.StringVar(&o.format, "format", "text", "output format: text, json or html")
	fs.StringVar(&o.reportPath, "report", "", "also write the JSON report to this file")
	fs.StringVar(&o.failOn, "fail-on", "medium", "lowest severity that makes the exit code non-zero: critical, high, medium, low or none")
	fs.StringVar(&o.color, "color", "auto", "colorize text output: auto, always or never (NO_COLOR is honored)")
	fs.BoolVar(&o.explain, "explain", false, "print each finding's explanation in text output")
	fs.StringVar(&o.loadRestrict, "load-restrictor", collector.LoadRootOnly, "kustomize load restrictor for both overlays: rootOnly or none")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(env.Stderr, "drift: unexpected argument %q\n", fs.Arg(0))
		return ExitUsage
	}
	code, err := runDrift(&o, env)
	if err != nil {
		fmt.Fprintln(env.Stderr, "drift:", err)
		if errors.Is(err, errUsage) {
			return ExitUsage
		}
		return ExitError
	}
	return code
}

func runDrift(o *driftOptions, env Env) (int, error) {
	if o.base == "" || o.target == "" {
		return 0, fmt.Errorf("%w: --base and --target are both required", errUsage)
	}
	if sameDir(o.base, o.target) {
		return 0, fmt.Errorf("%w: --base and --target are the same directory", errUsage)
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
	for _, info := range drift.Rules() {
		if _, ok := cfg.Rules[info.ID]; ok {
			return 0, fmt.Errorf("config: rules.%s: the rules section applies to check only; use drift.allowlist to accept a drift difference", info.ID)
		}
	}
	opts, err := drift.NewOptions(cfg.Drift)
	if err != nil {
		return 0, err
	}
	lr, err := collector.ParseLoadRestrictor(o.loadRestrict)
	if err != nil {
		return 0, fmt.Errorf("%w: --load-restrictor: %w", errUsage, err)
	}
	build := collector.ManifestOptions{LoadRestrictor: lr}
	base, err := collector.ManifestsWith(o.base, build)
	if err != nil {
		return 0, err
	}
	target, err := collector.ManifestsWith(o.target, build)
	if err != nil {
		return 0, err
	}
	findings, err := drift.Diff(base, target, opts)
	if err != nil {
		return 0, err
	}
	rep := report.BuildDrift(base, target, findings, report.Options{Version: version.Version, Now: time.Now()})
	if o.reportPath != "" {
		if err := writeJSONFile(rep.WriteJSON, o.reportPath); err != nil {
			return 0, err
		}
	}
	err = writeReport(rep, o.format, env.Stdout, report.TextOptions{Color: color, Explain: o.explain})
	if err != nil {
		return 0, err
	}
	worst, found := rep.WorstSeverity()
	if !found || failOn == 0 || worst < failOn {
		return ExitOK, nil
	}
	return ExitCodeFor(worst), nil
}

// sameDir reports whether two paths name the same directory, following
// symlinks. A path that cannot be read is left to the collector to report.
func sameDir(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
