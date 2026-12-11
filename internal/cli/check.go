package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/config"
	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/llm"
	"github.com/rbalukja15/k8s-doctor/internal/patch"
	"github.com/rbalukja15/k8s-doctor/internal/report"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
	"github.com/rbalukja15/k8s-doctor/internal/version"
)

const checkUsage = `Usage: k8s-doctor check [flags]

Analyze one input and report findings, most severe first. Exactly one of
--snapshot, --cluster, --manifests or --root is required. --root checks
every kustomize target of a GitOps repository and writes a v2 report.

Exit codes:
  0   no findings at or above --fail-on
  1   error (bad input, unreadable config, failed write)
  2   usage error
  10  worst finding at or above --fail-on is low
  11  ... medium
  12  ... high
  13  ... critical

Flags:
`

// errUsage marks errors that should exit with ExitUsage.
var errUsage = errors.New("usage")

const (
	llmExplanationDeadline = 2 * time.Minute
	llmExplanationWorkers  = 4
)

// listFlag is a repeatable, comma-separated string flag.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*l = append(*l, s)
		}
	}
	return nil
}

type checkOptions struct {
	input      inputOptions
	configPath string
	format     string
	reportPath string
	failOn     string
	color      string
	llm        bool
	noLLM      bool
	explain    bool
	enable     listFlag
	disable    listFlag
	patches    bool
	schemas    string
	// root, targets and failOnBuildError drive a multi-target run.
	root             string
	targets          string
	failOnBuildError bool
	// changed and diffBase narrow --root to the targets a change affects.
	changed  listFlag
	diffBase string
}

func check(args []string, env Env) int {
	var o checkOptions
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.Usage = func() {
		fmt.Fprint(env.Stderr, checkUsage)
		fs.PrintDefaults()
	}
	o.input.register(fs, true)
	fs.StringVar(&o.configPath, "config", "", "config file (default ./"+config.DefaultFileName+" if present)")
	fs.StringVar(&o.format, "format", "text", "output format: text, json or html")
	fs.StringVar(&o.reportPath, "report", "", "also write the JSON report to this file")
	fs.StringVar(&o.failOn, "fail-on", "high", "lowest severity that makes the exit code non-zero: critical, high, medium, low or none")
	fs.StringVar(&o.color, "color", "auto", "colorize text output: auto, always or never (NO_COLOR is honored)")
	fs.BoolVar(&o.llm, "llm", false, "use the configured LLM explanation provider")
	fs.BoolVar(&o.noLLM, "no-llm", false, "never call an LLM; explanations come from rule descriptions")
	fs.BoolVar(&o.explain, "explain", false, "print each finding's explanation in text output")
	fs.Var(&o.enable, "enable-rule", "enable rules by ID (repeatable, comma-separated)")
	fs.Var(&o.disable, "disable-rule", "disable rules by ID (repeatable, comma-separated)")
	fs.BoolVar(&o.patches, "patches", false, "with --manifests, suggest patches that pass the schema and re-run gates (shown, never applied)")
	fs.StringVar(&o.schemas, "schemas", defaultSchemaDir(env), "Kubernetes JSON schema directory for --patches (make schemas; or $"+schemaDirEnv+")")
	fs.StringVar(&o.root, "root", "", "check every kustomize target found under this repository root (see k8s-doctor targets); writes a v2 report")
	fs.StringVar(&o.targets, "targets", "", `with --root, only targets whose path matches this pattern ("*" does not cross "/")`)
	fs.BoolVar(&o.failOnBuildError, "fail-on-build-error", false, "with --root, exit 1 when any target fails to build")
	fs.Var(&o.changed, "changed", "with --root, check only targets these changed files affect (repeatable, comma-separated; - reads paths from stdin)")
	fs.StringVar(&o.diffBase, "diff-base", "", "with --root, check only targets affected by git diff --name-only <ref>...HEAD")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(env.Stderr, "check: unexpected argument %q\n", fs.Arg(0))
		return ExitUsage
	}

	code, err := runCheck(&o, env)
	if err != nil {
		fmt.Fprintln(env.Stderr, "check:", err)
		if errors.Is(err, errUsage) {
			return ExitUsage
		}
		return ExitError
	}
	return code
}

func runCheck(o *checkOptions, env Env) (int, error) {
	if o.root != "" {
		return runCheckRoot(o, env)
	}
	if o.input.cluster && o.input.multiContext() {
		if o.targets != "" || o.failOnBuildError || len(o.changed) > 0 || o.diffBase != "" {
			return 0, fmt.Errorf("%w: --targets, --fail-on-build-error, --changed and --diff-base need --root", errUsage)
		}
		return runCheckContexts(o, env)
	}
	if o.targets != "" || o.failOnBuildError || len(o.changed) > 0 || o.diffBase != "" {
		return 0, fmt.Errorf("%w: --targets, --fail-on-build-error, --changed and --diff-base need --root", errUsage)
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
	if o.patches && o.input.manifests == "" {
		return 0, fmt.Errorf("%w: --patches needs --manifests: only manifests can be patched", errUsage)
	}

	cfg, err := loadConfig(o.configPath)
	if err != nil {
		return 0, err
	}
	o.input.inspectKeys = cfg.Inspect.ConfigMapKeys
	if o.input.cluster && (len(cfg.Inspect.ConfigMapKeys) > 0 || len(cfg.Inspect.ConfigMaps) > 0) {
		fmt.Fprintln(env.Stderr, "warning: inspect (configMapKeys, configMaps) is not read in cluster mode yet; the snapshot holds no ConfigMap values")
	}
	snap, err := o.input.load()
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
	res := engine.Run(snap)
	explanations := map[string]string{}
	if o.llm && !o.noLLM && cfg.LLM.Provider == "" {
		return 0, fmt.Errorf("%w: --llm requires llm.provider in the config", errUsage)
	}
	llmEnabled := o.llm && !o.noLLM
	llmUsed := false
	groups := correlate.Groups(snap, res.Findings)
	narratives := map[string]string{}
	if llmEnabled {
		provider, err := llm.NewFromConfig(cfg.LLM, env.Getenv)
		if err != nil {
			return 0, err
		}
		var failed int
		var firstFailure error
		// One time limit covers all LLM work. Narratives go first, with at
		// most half of it: there are few of them and they are the most
		// useful text, so slow explanations must not starve them, nor
		// they the explanations.
		ctx, cancel := context.WithTimeout(context.Background(), llmExplanationDeadline)
		narrCtx, narrCancel := context.WithTimeout(ctx, llmExplanationDeadline/2)
		var narrFailed int
		var narrFailure error
		narratives, narrFailed, narrFailure = narrateGroups(narrCtx, provider, groups, res.Findings, reg, *snap)
		narrCancel()
		explanations, failed, firstFailure = explainFindings(ctx, provider, res.Findings, reg, *snap)
		cancel()
		llmUsed = len(explanations) > 0 || len(narratives) > 0
		if narrFailed > 0 {
			fmt.Fprintf(env.Stderr, "warning: LLM narratives failed for %d of %d groups (first failure: %s); groups are shown without one\n",
				narrFailed, len(groups), strings.TrimSpace(llm.RedactText(narrFailure.Error())))
		}
		if failed > 0 {
			reason := "unknown LLM error"
			if firstFailure != nil {
				reason = strings.TrimSpace(llm.RedactText(firstFailure.Error()))
			}
			fmt.Fprintf(env.Stderr, "warning: LLM explanations failed for %d of %d findings (first failure: %s); using rule descriptions\n", failed, len(res.Findings), reason)
		}
	}
	var patches map[string]report.Patch
	if o.patches {
		if patches, err = draftPatches(o, snap, engine, res.Findings, env); err != nil {
			return 0, err
		}
	}
	rep := report.Build(snap, reg, engine, res, report.Options{
		Version:      version.Version,
		Now:          time.Now(),
		LLM:          llmUsed,
		Explanations: explanations,
		Groups:       groups,
		Narratives:   narratives,
		Patches:      patches,
	})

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

type explanationResult struct {
	id   string
	text string
	err  error
}

func explainFindings(ctx context.Context, provider llm.Client, findings []rules.Finding, reg *rules.Registry, snap snapshot.Snapshot) (map[string]string, int, error) {
	explanations := make(map[string]string, len(findings))
	if len(findings) == 0 {
		return explanations, 0, nil
	}

	jobs := make(chan rules.Finding, len(findings))
	results := make(chan explanationResult, len(findings))
	for _, finding := range findings {
		jobs <- finding
	}
	close(jobs)

	workers := min(llmExplanationWorkers, len(findings))
	for range workers {
		go func() {
			for finding := range jobs {
				if err := ctx.Err(); err != nil {
					results <- explanationResult{id: finding.ID, err: err}
					continue
				}
				rule, ok := reg.Get(finding.RuleID)
				if !ok {
					results <- explanationResult{id: finding.ID, err: fmt.Errorf("rule %q is not registered", finding.RuleID)}
					continue
				}
				text, err := llm.ExplainFinding(ctx, provider, finding, rule.Description(), snap)
				results <- explanationResult{id: finding.ID, text: text, err: err}
			}
		}()
	}

	failed := 0
	var firstFailure error
	for range findings {
		result := <-results
		if result.err != nil || result.text == "" {
			failed++
			if firstFailure == nil {
				firstFailure = result.err
				if firstFailure == nil {
					firstFailure = errors.New("provider returned an empty explanation")
				}
			}
			continue
		}
		explanations[result.id] = result.text
	}
	return explanations, failed, firstFailure
}

// schemaDirEnv overrides the default --schemas directory.
const schemaDirEnv = "K8S_DOCTOR_SCHEMAS"

// defaultSchemaDir is $K8S_DOCTOR_SCHEMAS, or where make schemas puts the
// schemas when run from the repository root.
func defaultSchemaDir(env Env) string {
	if env.Getenv != nil {
		if dir := env.Getenv(schemaDirEnv); dir != "" {
			return dir
		}
	}
	return ".cache/schemas/v1.31.0-standalone-strict"
}

// draftPatches drafts and gates a patch per finding and reports on stderr
// how many a gate suppressed.
func draftPatches(o *checkOptions, snap *snapshot.Snapshot, engine *rules.Engine, findings []rules.Finding, env Env) (map[string]report.Patch, error) {
	docs, err := collector.DocumentsWith(o.input.manifests, collector.ManifestOptions{LoadRestrictor: o.input.loadRestrictor})
	if err != nil {
		return nil, err
	}
	d, err := patch.New(docs, snap, engine, o.schemas)
	if err != nil {
		return nil, err
	}
	drafted, suppressed := d.DraftAll(findings)
	out := make(map[string]report.Patch, len(drafted))
	for id, p := range drafted {
		out[id] = report.Patch{Action: p.Action, Resource: p.Resource, Diff: p.Diff, Note: p.Note}
	}
	var gated, setup []patch.Suppressed
	for _, s := range suppressed {
		if s.Setup {
			setup = append(setup, s)
		} else {
			gated = append(gated, s)
		}
	}
	if len(setup) > 0 {
		fmt.Fprintf(env.Stderr, "warning: %d %s not shown because %s has no schema for the kind (first: %s); check --schemas\n",
			len(setup), plural(len(setup), "patch is", "patches are"), o.schemas, setup[0].Reason)
	}
	if len(gated) > 0 {
		fmt.Fprintf(env.Stderr, "note: %d drafted %s failed a gate and %s not shown (first: %s)\n",
			len(gated), plural(len(gated), "patch", "patches"), plural(len(gated), "is", "are"), gated[0].Reason)
	}
	return out, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// narrateGroups asks for a root-cause narrative per group, with the same
// bounded number of concurrent calls as explanations.
func narrateGroups(ctx context.Context, provider llm.Client, groups []correlate.Group, findings []rules.Finding, reg *rules.Registry, snap snapshot.Snapshot) (map[string]string, int, error) {
	out := map[string]string{}
	if len(groups) == 0 {
		return out, 0, nil
	}
	byID := map[string]rules.Finding{}
	for _, f := range findings {
		byID[f.ID] = f
	}
	type result struct {
		id, narrative string
		err           error
	}
	jobs := make(chan correlate.Group)
	results := make(chan result, len(groups))
	var wg sync.WaitGroup
	for range min(llmExplanationWorkers, len(groups)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for g := range jobs {
				fs := make([]rules.Finding, 0, len(g.FindingIDs))
				desc := map[string]string{}
				for _, id := range g.FindingIDs {
					f := byID[id]
					fs = append(fs, f)
					if rule, ok := reg.Get(f.RuleID); ok {
						desc[f.RuleID] = rule.Description()
					}
				}
				err := ctx.Err()
				var narrative string
				if err == nil {
					narrative, err = llm.NarrateGroup(ctx, provider, g, fs, desc, snap)
				}
				results <- result{g.ID, narrative, err}
			}
		}()
	}
	for _, g := range groups {
		jobs <- g
	}
	close(jobs)
	wg.Wait()
	close(results)

	// Report the first failure in group order, so the warning is stable.
	errs := map[string]error{}
	for r := range results {
		if r.err != nil {
			errs[r.id] = r.err
			continue
		}
		out[r.id] = r.narrative
	}
	var first error
	for _, g := range groups {
		if err, ok := errs[g.ID]; ok {
			first = err
			break
		}
	}
	return out, len(errs), first
}

// parseFailOn returns the threshold severity, or 0 for "none".
func parseFailOn(v string) (rules.Severity, error) {
	if strings.EqualFold(v, "none") {
		return 0, nil
	}
	s, err := rules.ParseSeverity(v)
	if err != nil {
		return 0, fmt.Errorf("%w: --fail-on: %w", errUsage, err)
	}
	return s, nil
}

func loadConfig(path string) (*config.Config, error) {
	if path == "" {
		return config.LoadDefault(".")
	}
	return config.Load(path)
}

// applyRuleFlags layers --enable-rule and --disable-rule over the config
// file. A rule named in both is an error rather than a silent precedence.
func applyRuleFlags(cfg *config.Config, enable, disable []string) error {
	if len(enable)+len(disable) == 0 {
		return nil
	}
	if cfg.Rules == nil {
		cfg.Rules = map[string]config.RuleConfig{}
	}
	disabled := map[string]bool{}
	for _, id := range disable {
		disabled[id] = true
	}
	set := func(id string, on bool) {
		rc := cfg.Rules[id]
		rc.Enabled = &on
		cfg.Rules[id] = rc
	}
	for _, id := range enable {
		if disabled[id] {
			return fmt.Errorf("%w: rule %q is both enabled and disabled", errUsage, id)
		}
		set(id, true)
	}
	for _, id := range disable {
		set(id, false)
	}
	return nil
}

func useColor(mode string, env Env) (bool, error) {
	switch mode {
	case "always":
		return true, nil
	case "never":
		return false, nil
	case "auto":
		if env.Getenv != nil && env.Getenv("NO_COLOR") != "" {
			return false, nil
		}
		f, ok := env.Stdout.(*os.File)
		if !ok {
			return false, nil
		}
		info, err := f.Stat()
		return err == nil && info.Mode()&os.ModeCharDevice != 0, nil
	default:
		return false, fmt.Errorf("%w: --color must be auto, always or never, got %q", errUsage, mode)
	}
}

// writeJSONFile creates path and writes a report to it with write.
func writeJSONFile(write func(io.Writer) error, path string) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	return write(f)
}

// checkFormat validates --format.
func checkFormat(format string) error {
	switch format {
	case "text", "json", "html":
		return nil
	}
	return fmt.Errorf("%w: --format must be text, json or html, got %q", errUsage, format)
}

// writeReport renders the report to w in the --format the user chose.
func writeReport(rep *report.Report, format string, w io.Writer, text report.TextOptions) error {
	switch format {
	case "json":
		return rep.WriteJSON(w)
	case "html":
		return rep.WriteHTML(w)
	}
	return rep.WriteText(w, text)
}
