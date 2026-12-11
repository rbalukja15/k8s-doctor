package cli

import (
	"bytes"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

type hostParams struct {
	Patterns []string `json:"patterns" doc:"host globs that are internal"`
}

// hostRule is a rule with params, for the listing.
type hostRule struct{}

func (hostRule) ID() string                                  { return "host-internal" }
func (hostRule) Category() string                            { return "test" }
func (hostRule) Severity() rules.Severity                    { return rules.SeverityHigh }
func (hostRule) Modes() []snapshot.Mode                      { return rules.AllModes }
func (hostRule) Description() string                         { return "test" }
func (hostRule) Evaluate(*snapshot.Snapshot) []rules.Finding { return nil }
func (hostRule) Params() any                                 { return &hostParams{} }
func (r hostRule) WithParams(any) (rules.Rule, error)        { return r, nil }
func (hostRule) ParamsExample() string {
	return "patterns:\n  - \"*.internal.example.com\"\n"
}

func TestListRulesShowsParams(t *testing.T) {
	var out bytes.Buffer
	if code := listRules(&out, rules.NewRegistry().MustRegister(hostRule{})); code != ExitOK {
		t.Fatalf("code %d", code)
	}
	want := `ID             SEVERITY  CATEGORY  MODES             PARAMS
host-internal  high      test      manifest,cluster  yes

host-internal params:
  patterns  list of string  host globs that are internal
  example (.k8s-doctor.yaml):
    rules:
      host-internal:
        params:
          patterns:
            - "*.internal.example.com"
`
	if got := out.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
