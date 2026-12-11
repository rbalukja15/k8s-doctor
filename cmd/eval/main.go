// Command eval measures detection precision and recall over the labeled
// fixtures. It runs offline: no cluster, no network, no LLM. Run it with
// make eval.
//
// With -llm it also asks the configured LLM provider to explain every
// finding the rule fixtures produce and reports the faithfulness pass rate
// (make eval-llm). That needs the llm block of the config and the endpoint
// in K8S_DOCTOR_LLM_ENDPOINT.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/config"
	"github.com/rbalukja15/k8s-doctor/internal/eval"
	"github.com/rbalukja15/k8s-doctor/internal/llm"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
)

// callTimeout bounds one explanation, retries included.
const callTimeout = 2 * time.Minute

func main() {
	root := flag.String("fixtures", "fixtures", "fixtures directory")
	asJSON := flag.Bool("json", false, "print the report as JSON")
	strict := flag.Bool("strict", false, "exit 1 if any finding is missing or unexpected")
	withLLM := flag.Bool("llm", false, "also explain every finding with the configured LLM and report the faithfulness pass rate")
	configPath := flag.String("config", "", "config file with the llm block (default: .k8s-doctor.yaml when present)")
	updateDocs := flag.String("update-docs", "", "comma-separated Markdown files whose generated results section to rewrite (make eval-docs)")
	flag.Parse()

	reg := checks.Registry()
	rep, err := eval.Run(*root, reg)
	if err != nil {
		fail(err)
	}
	var faith *eval.Faithfulness
	if *withLLM {
		var cfg *config.Config
		if *configPath == "" {
			cfg, err = config.LoadDefault(".")
		} else {
			cfg, err = config.Load(*configPath)
		}
		if err != nil {
			fail(err)
		}
		client, err := llm.NewFromConfig(cfg.LLM, os.Getenv)
		if err != nil {
			fail(fmt.Errorf("-llm: %w", err))
		}
		faith, err = eval.RunFaithfulness(context.Background(), *root, reg, client, callTimeout)
		if err != nil {
			fail(err)
		}
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if faith != nil {
			err = enc.Encode(struct {
				Detection    *eval.Report       `json:"detection"`
				Faithfulness *eval.Faithfulness `json:"faithfulness"`
			}{rep, faith})
		} else {
			err = enc.Encode(rep)
		}
	} else {
		err = rep.WriteText(os.Stdout)
		if err == nil && faith != nil {
			err = faith.WriteText(os.Stdout)
		}
	}
	if err != nil {
		fail(err)
	}
	if *updateDocs != "" && len(rep.Mismatches) > 0 {
		// A table with misses or false positives must not become the
		// published baseline, strict or not.
		fmt.Fprintln(os.Stderr, "eval: fixtures mismatch, docs not updated")
		os.Exit(1)
	}
	if *strict && len(rep.Mismatches) > 0 {
		os.Exit(1)
	}
	if *updateDocs != "" {
		var b strings.Builder
		if err := rep.WriteMarkdown(&b); err != nil {
			fail(err)
		}
		for _, path := range strings.Split(*updateDocs, ",") {
			if err := eval.UpdateDoc(path, b.String()); err != nil {
				fail(err)
			}
		}
	}
	if faith != nil && faith.Errors > 0 && faith.Passed+faith.Rejected == 0 {
		fail(fmt.Errorf("-llm: every provider call failed (%d errors); check the endpoint and key", faith.Errors))
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "eval:", err)
	os.Exit(2)
}
