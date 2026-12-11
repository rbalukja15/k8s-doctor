package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/config"
)

func TestParse(t *testing.T) {
	c, err := config.Parse([]byte(`
rules:
  probe-liveness-missing:
    enabled: false
  image-tag-mutable:
    severity: high
drift:
  presets: [replicas, imageTags]
  allowlist:
    - spec.replicas
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.RuleEnabled("probe-liveness-missing") {
		t.Error("probe-liveness-missing should be disabled")
	}
	if !c.RuleEnabled("image-tag-mutable") || !c.RuleEnabled("not-mentioned") {
		t.Error("rules are enabled unless disabled")
	}
	if c.Rules["image-tag-mutable"].Severity != "high" {
		t.Error("severity override not parsed")
	}
	if len(c.Drift.Allowlist) != 1 {
		t.Error("drift allowlist not parsed")
	}
	if c.Drift.Presets == nil || len(*c.Drift.Presets) != 2 {
		t.Error("drift presets not parsed")
	}
}

func TestParseRejectsUnknownKeys(t *testing.T) {
	if _, err := config.Parse([]byte("rulez: {}\n")); err == nil {
		t.Error("expected an error for an unknown top-level key")
	}
	if _, err := config.Parse([]byte("rules:\n  x:\n    enable: false\n")); err == nil {
		t.Error("expected an error for a misspelled rule option")
	}
	for _, field := range []string{"endpoint", "apiKeyEnv"} {
		data := []byte("llm:\n  provider: openai-compatible\n  " + field + ": value\n")
		if _, err := config.Parse(data); err == nil {
			t.Errorf("expected repository config field %q to be rejected", field)
		}
	}
}

func TestLoadDefault(t *testing.T) {
	dir := t.TempDir()
	c, err := config.LoadDefault(dir)
	if err != nil || c == nil || len(c.Rules) != 0 {
		t.Fatalf("missing file should give the default config, got %+v, %v", c, err)
	}
	if err := os.WriteFile(filepath.Join(dir, config.DefaultFileName), []byte("rules:\n  x:\n    enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = config.LoadDefault(dir)
	if err != nil || c.RuleEnabled("x") {
		t.Fatalf("config file not loaded: %+v, %v", c, err)
	}
}

func TestParseKeepsRuleParams(t *testing.T) {
	c, err := config.Parse([]byte("rules:\n  some-rule:\n    params:\n      hosts: [a.example.com]\n      max: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(c.Rules["some-rule"].Params); got != `{"hosts":["a.example.com"],"max":2}` {
		t.Errorf("params %s", got)
	}
}

func TestKustomizeLoadRestrictor(t *testing.T) {
	c, err := config.Parse([]byte(`
kustomize:
  loadRestrictor:
    - path: "deployables/*/overlays/*/tenant/initech"
      value: rootOnly
    - path: "deployables/*/overlays/*/tenant/*"
      value: LoadRestrictionsNone
`))
	if err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{
		"deployables/web/overlays/prod/tenant/acme":    "none",
		"deployables/web/overlays/prod/tenant/initech": "rootOnly",
		"deployables/web/overlays/staging":             "",
	} {
		got, ok := c.Kustomize.LoadRestrictorFor(target)
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q, %v; want %q", target, got, ok, want)
		}
	}
	for name, raw := range map[string]string{
		"bad value":   "kustomize:\n  loadRestrictor:\n    - {path: a, value: sometimes}\n",
		"no value":    "kustomize:\n  loadRestrictor:\n    - {path: a}\n",
		"no path":     "kustomize:\n  loadRestrictor:\n    - {value: none}\n",
		"bad pattern": "kustomize:\n  loadRestrictor:\n    - {path: \"[a-\", value: none}\n",
		"unknown key": "kustomize:\n  loadRestrictors: []\n",
	} {
		if _, err := config.Parse([]byte(raw)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestInspect(t *testing.T) {
	c, err := config.Parse([]byte("inspect:\n  configMapKeys: [\"*_URL\", apisix.yaml]\n  configMaps:\n    - {namespace: gw, name: apisix}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Inspect.ConfigMapKeys) != 2 || c.Inspect.ConfigMaps[0].Name != "apisix" {
		t.Errorf("inspect %+v", c.Inspect)
	}
	for name, raw := range map[string]string{
		"bad pattern":  "inspect:\n  configMapKeys: [\"[a-\"]\n",
		"empty":        "inspect:\n  configMapKeys: [\"\"]\n",
		"no namespace": "inspect:\n  configMaps:\n    - {name: apisix}\n",
		"unknown key":  "inspect:\n  configMapKey: [a]\n",
	} {
		if _, err := config.Parse([]byte(raw)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
