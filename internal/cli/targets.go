package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/rbalukja15/k8s-doctor/internal/targets"
)

const targetsUsage = `Usage: k8s-doctor targets --root <dir> [flags]

List the kustomize targets k8s-doctor finds in a GitOps repository. Argo CD
Applications under the root name the targets (spec.source.path and each
spec.sources[].path, relative to the root). Without any Applications, every
kustomization that no other kustomization references is a target. Helm
charts and paths outside the root are listed as skipped, with the reason.

Flags:
`

func targetsCmd(args []string, env Env) int {
	fs := flag.NewFlagSet("targets", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	fs.Usage = func() {
		fmt.Fprint(env.Stderr, targetsUsage)
		fs.PrintDefaults()
	}
	root := fs.String("root", "", "repository root to search")
	glob := fs.String("targets", "", `only targets whose path matches this pattern, relative to the root ("*" does not cross "/")`)
	format := fs.String("format", "text", "text or json")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(env.Stderr, "targets: unexpected argument %q\n", fs.Arg(0))
		return ExitUsage
	}
	if *root == "" {
		fmt.Fprintln(env.Stderr, "targets: --root is required")
		return ExitUsage
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintf(env.Stderr, "targets: --format must be text or json, not %q\n", *format)
		return ExitUsage
	}
	res, err := targets.Discover(*root)
	if err != nil {
		fmt.Fprintln(env.Stderr, "targets:", err)
		return ExitError
	}
	if res.Targets, err = targets.Filter(res.Targets, *glob); err != nil {
		fmt.Fprintln(env.Stderr, "targets:", err)
		return ExitUsage
	}
	if *format == "json" {
		enc := json.NewEncoder(env.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			fmt.Fprintln(env.Stderr, "targets:", err)
			return ExitError
		}
		return ExitOK
	}
	tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PATH\tSOURCE\tAPPLICATIONS")
	for _, t := range res.Targets {
		apps := strings.Join(t.Applications, ",")
		if apps == "" {
			apps = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.Path, t.Source, apps)
	}
	if err := tw.Flush(); err != nil {
		fmt.Fprintln(env.Stderr, "targets:", err)
		return ExitError
	}
	if len(res.Targets) == 0 {
		fmt.Fprintln(env.Stdout, "No targets found.")
	}
	if len(res.Skipped) > 0 {
		fmt.Fprintln(env.Stdout, "\nSkipped:")
		for _, s := range res.Skipped {
			what := strings.TrimSpace(s.Application + " " + s.Path)
			if what == "" {
				fmt.Fprintf(env.Stdout, "  %s: %s\n", s.File, s.Reason)
				continue
			}
			fmt.Fprintf(env.Stdout, "  %s (%s): %s\n", what, s.File, s.Reason)
		}
	}
	return ExitOK
}
