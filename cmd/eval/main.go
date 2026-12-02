// Command eval measures detection precision and recall over the labeled
// fixtures. It runs offline: no cluster, no network, no LLM. Run it with
// make eval.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/rbalukja15/k8s-doctor/internal/eval"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
)

func main() {
	root := flag.String("fixtures", "fixtures", "fixtures directory")
	asJSON := flag.Bool("json", false, "print the report as JSON")
	strict := flag.Bool("strict", false, "exit 1 if any finding is missing or unexpected")
	flag.Parse()
	rep, err := eval.Run(*root, checks.Registry())
	if err != nil {
		fmt.Fprintln(os.Stderr, "eval:", err)
		os.Exit(2)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(rep)
	} else {
		err = rep.WriteText(os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "eval:", err)
		os.Exit(2)
	}
	if *strict && len(rep.Mismatches) > 0 {
		os.Exit(1)
	}
}
