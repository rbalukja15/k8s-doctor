// Package config loads .k8s-doctor.yaml: rule toggles, severity overrides
// and (from #29) the overlay-drift allowlist, all in one file.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// DefaultFileName is the config file looked up in the working directory.
const DefaultFileName = ".k8s-doctor.yaml"

// Config is the parsed config file. The zero value is the default config:
// every rule enabled at its default severity.
type Config struct {
	// Rules is keyed by rule ID.
	Rules map[string]RuleConfig `json:"rules,omitempty"`
	// Drift configures overlay-drift detection (#14).
	Drift Drift `json:"drift,omitzero"`
	// LLM configures the optional explanation provider. An empty Provider keeps
	// the command fully offline and uses rule descriptions.
	LLM LLM `json:"llm,omitzero"`
	// Kustomize tunes kustomize builds in check --root (#39).
	Kustomize Kustomize `json:"kustomize,omitzero"`
	// Inspect opts in to keeping ConfigMap values (#44, ADR-0003).
	Inspect Inspect `json:"inspect,omitzero"`
}

// Inspect names the ConfigMap values the snapshot may keep. Without it the
// snapshot holds no ConfigMap value at all.
type Inspect struct {
	// ConfigMapKeys are path.Match patterns on ConfigMap keys, in both
	// modes.
	ConfigMapKeys []string `json:"configMapKeys,omitempty"`
	// ConfigMaps are the ConfigMaps cluster mode may read values from;
	// manifest mode ignores it.
	ConfigMaps []NamespacedName `json:"configMaps,omitempty"`
}

// NamespacedName names one namespaced object.
type NamespacedName struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// Kustomize configures how targets are built.
type Kustomize struct {
	// LoadRestrictor overrides --load-restrictor for targets whose path,
	// relative to the root, matches. The first matching entry wins.
	LoadRestrictor []PathValue `json:"loadRestrictor,omitempty"`
}

// PathValue is a setting for the targets whose path matches Path, a
// path.Match pattern ("*" does not cross "/").
type PathValue struct {
	Path  string `json:"path"`
	Value string `json:"value"`
}

// LoadRestrictorFor returns the configured load restrictor for a target
// path, and false when no entry matches.
func (k Kustomize) LoadRestrictorFor(target string) (string, bool) {
	for _, e := range k.LoadRestrictor {
		if ok, _ := path.Match(strings.TrimSuffix(e.Path, "/"), target); ok {
			return e.Value, true
		}
	}
	return "", false
}

// LLM configures an OpenAI-compatible explanation provider. The endpoint and
// API key are supplied through process environment variables, not this file.
type LLM struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Timeout  string `json:"timeout,omitempty"`
	Retries  *int   `json:"retries,omitempty"`
}

// RuleConfig overrides one rule.
type RuleConfig struct {
	// Enabled defaults to true when unset.
	Enabled *bool `json:"enabled,omitempty"`
	// Severity replaces the rule's default severity when set.
	Severity string `json:"severity,omitempty"`
	// Params holds the rule's own settings, as JSON. Only rules that take
	// params accept it; the rule engine decodes it strictly.
	Params json.RawMessage `json:"params,omitempty"`
}

// Drift configures overlay-drift detection.
type Drift struct {
	// Presets names built-in groups of expected differences (replicas,
	// resources, imageTags, hostnames, hpaBounds, ingressClassAndIssuer,
	// ipAllowlists). Unset means the defaults; an empty list means none.
	Presets *[]string `json:"presets,omitempty"`
	// Allowlist holds more field-path globs whose differences between
	// overlays are expected, e.g. "spec.replicas" or
	// "Deployment:spec.template.spec.containers[*].env[name=LOG_LEVEL]**".
	// * matches within one path segment, ** across segments.
	Allowlist []string `json:"allowlist,omitempty"`
}

// RuleEnabled reports whether the rule is enabled (the default).
func (c *Config) RuleEnabled(id string) bool {
	rc, ok := c.Rules[id]
	if !ok || rc.Enabled == nil {
		return true
	}
	return *rc.Enabled
}

// Parse parses config YAML. Unknown keys are errors, so a misspelled
// option is reported instead of silently ignored.
func Parse(data []byte) (*Config, error) {
	var c Config
	if err := yaml.UnmarshalStrict(data, &c); err != nil {
		return nil, err
	}
	for i, e := range c.Kustomize.LoadRestrictor {
		if e.Path == "" {
			return nil, fmt.Errorf("kustomize.loadRestrictor[%d]: path is required", i)
		}
		if _, err := path.Match(e.Path, ""); err != nil {
			return nil, fmt.Errorf("kustomize.loadRestrictor[%d]: bad path pattern %q: %w", i, e.Path, err)
		}
		// The same spellings as --load-restrictor, stored in the short
		// form. Unlike the flag, the value is required.
		v, err := collector.ParseLoadRestrictor(e.Value)
		if e.Value == "" || err != nil {
			return nil, fmt.Errorf("kustomize.loadRestrictor[%d]: value must be none or rootOnly, got %q", i, e.Value)
		}
		c.Kustomize.LoadRestrictor[i].Value = v
	}
	for i, p := range c.Inspect.ConfigMapKeys {
		if _, err := path.Match(p, ""); p == "" || err != nil {
			return nil, fmt.Errorf("inspect.configMapKeys[%d]: bad pattern %q", i, p)
		}
	}
	for i, r := range c.Inspect.ConfigMaps {
		if r.Namespace == "" || r.Name == "" {
			return nil, fmt.Errorf("inspect.configMaps[%d]: namespace and name are required", i)
		}
	}
	return &c, nil
}

// Load reads a config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// LoadDefault loads DefaultFileName from dir, or returns the default config
// when the file does not exist.
func LoadDefault(dir string) (*Config, error) {
	c, err := Load(filepath.Join(dir, DefaultFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return &Config{}, nil
	}
	return c, err
}
