package rules_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/config"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// nameParams is the params struct of nameRule.
type nameParams struct {
	Names []string `json:"names" doc:"workload names to flag"`
	Limit int      `json:"limit,omitempty" doc:"most findings to report"`
	_     string   // unexported fields are not params
}

// nameRule flags the workloads its params name, and cannot run without them.
type nameRule struct {
	fakeRule
	params *nameParams
}

func (r nameRule) Params() any { return &nameParams{} }

func (r nameRule) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return nil, rules.ErrParamsRequired
	}
	r.params = p.(*nameParams)
	return r, nil
}

func (r nameRule) ParamsExample() string { return "names: [a]\n" }

func (r nameRule) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	var out []rules.Finding
	for i := range s.Spec.Workloads {
		w := &s.Spec.Workloads[i]
		if slices.Contains(r.params.Names, w.Name) {
			out = append(out, rules.Finding{Resource: w.Ref(), Message: "named"})
		}
	}
	return out
}

// oddRule misbehaves in WithParams as told.
type oddRule struct {
	nameRule
	panics bool
}

func (r oddRule) WithParams(any) (rules.Rule, error) {
	if r.panics {
		panic("boom")
	}
	return fakeRule{id: "other-id", sev: rules.SeverityLow, modes: rules.AllModes}, nil
}

func newNameRule() nameRule {
	return nameRule{fakeRule: fakeRule{id: "name-flagged", sev: rules.SeverityLow, modes: rules.AllModes}}
}

func parse(t *testing.T, yaml string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestParamsReachTheRule(t *testing.T) {
	cfg := parse(t, "rules:\n  name-flagged:\n    params:\n      names: [b]\n")
	res := newEngine(t, cfg, newNameRule()).Run(testSnapshot(snapshot.ModeManifest))
	if len(res.Findings) != 1 || res.Findings[0].Resource.Name != "b" || len(res.NotRun) != 0 {
		t.Errorf("result %+v", res)
	}
}

// TestUnknownParamKeyFails is the #45 acceptance check: a misspelled key
// fails loading and the message names the rule and the key.
func TestUnknownParamKeyFails(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want []string
	}{
		"unknown key": {
			"rules:\n  name-flagged:\n    params:\n      nmes: [b]\n",
			[]string{`rule "name-flagged"`, `unknown key "nmes"`},
		},
		"wrong type": {
			"rules:\n  name-flagged:\n    params:\n      limit: lots\n",
			[]string{`rule "name-flagged"`, "limit: must be an integer, not string"},
		},
		"not a map": {
			"rules:\n  name-flagged:\n    params: [b]\n",
			[]string{`rule "name-flagged"`, "params: must be an object, not array"},
		},
		"rule without params": {
			"rules:\n  plain:\n    params:\n      names: [b]\n",
			[]string{`rule "plain"`, "takes no params"},
		},
	}
	// Bad rule code is an error that names the rule, not a crash.
	for name, rule := range map[string]oddRule{"panic": {newNameRule(), true}, "other id": {newNameRule(), false}} {
		if _, err := rules.NewEngine(rules.NewRegistry().MustRegister(rule), parse(t, "rules:\n  name-flagged:\n    params: {names: [b]}\n")); err == nil || !strings.Contains(err.Error(), `rule "name-flagged"`) {
			t.Errorf("%s: error %v", name, err)
		}
	}
	// A bare "params:" on a rule that takes none is no params at all.
	reg := rules.NewRegistry().MustRegister(fakeRule{id: "plain", sev: rules.SeverityLow, modes: rules.AllModes})
	if _, err := rules.NewEngine(reg, parse(t, "rules:\n  plain:\n    params:\n")); err != nil {
		t.Errorf("bare params: %v", err)
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			reg := rules.NewRegistry().MustRegister(newNameRule(), fakeRule{id: "plain", sev: rules.SeverityLow, modes: rules.AllModes})
			_, err := rules.NewEngine(reg, parse(t, c.yaml))
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

func TestMissingParamsIsNotRunOnce(t *testing.T) {
	for _, yaml := range []string{"", "rules:\n  name-flagged:\n    severity: high\n", "rules:\n  name-flagged:\n    params: null\n"} {
		res := newEngine(t, parse(t, yaml), newNameRule()).Run(testSnapshot(snapshot.ModeManifest))
		if len(res.Findings) != 0 || len(res.RulesRun) != 0 || len(res.NotRun) != 1 ||
			!strings.Contains(res.NotRun[0].Reason, "needs rules.name-flagged.params") {
			t.Errorf("%q: result %+v", yaml, res)
		}
	}
	// Disabled wins: the user turned the rule off, so it does not ask for params.
	res := newEngine(t, parse(t, "rules:\n  name-flagged:\n    enabled: false\n"), newNameRule()).Run(testSnapshot(snapshot.ModeManifest))
	if len(res.NotRun) != 1 || res.NotRun[0].Reason != "disabled in config" {
		t.Errorf("disabled: %+v", res.NotRun)
	}
	// Turning a rule off gets past params it cannot accept.
	res = newEngine(t, parse(t, "rules:\n  name-flagged:\n    enabled: false\n    params: {nmes: [b]}\n"), newNameRule()).Run(testSnapshot(snapshot.ModeManifest))
	if len(res.NotRun) != 1 || res.NotRun[0].Reason != "disabled in config" {
		t.Errorf("disabled with bad params: %+v", res.NotRun)
	}
}

func TestParamFields(t *testing.T) {
	got := rules.ParamFields(newNameRule())
	want := []rules.ParamField{
		{Name: "names", Type: "list of string", Description: "workload names to flag"},
		{Name: "limit", Type: "integer", Description: "most findings to report"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

// nilParamsRule returns no params struct at all.
type nilParamsRule struct{ nameRule }

func (nilParamsRule) Params() any { return nil }

func TestParamFieldsNilParams(t *testing.T) {
	if got := rules.ParamFields(nilParamsRule{newNameRule()}); got != nil {
		t.Errorf("ParamFields = %v, want nil", got)
	}
}
