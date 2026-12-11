// Package apisix reads the routes and upstreams of an APISIX standalone
// configuration (apisix.yaml). Only the fields the rules read are kept, and
// ${VAR} placeholders stay as written: the inspected section of the
// snapshot says how they resolve.
package apisix

import (
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"
)

// Config is the part of apisix.yaml the rules read.
type Config struct {
	Routes        []Route        `json:"routes"`
	Upstreams     []Upstream     `json:"upstreams"`
	PluginConfigs []PluginConfig `json:"plugin_configs"`
}

// PluginConfig is a reusable set of plugins a route takes through
// plugin_config_id.
type PluginConfig struct {
	ID      string                     `json:"id"`
	Plugins map[string]json.RawMessage `json:"plugins"`
}

// Plugins returns the plugins that apply to the route: those of its
// plugin_config, overridden by its own. Plugins a route gets from a
// service (service_id) are not followed.
func (c *Config) Plugins(r *Route) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if r.PluginConfigID != "" {
		for _, pc := range c.PluginConfigs {
			if pc.ID == r.PluginConfigID {
				maps.Copy(out, pc.Plugins)
			}
		}
	}
	maps.Copy(out, r.Plugins)
	return out
}

// Route is one route.
type Route struct {
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	URI        string                     `json:"uri"`
	URIs       []string                   `json:"uris"`
	Methods    []string                   `json:"methods"`
	Plugins    map[string]json.RawMessage `json:"plugins"`
	Upstream   *Upstream                  `json:"upstream"`
	UpstreamID string                     `json:"upstream_id"`
	// PluginConfigID names a plugin_configs entry whose plugins apply.
	PluginConfigID string `json:"plugin_config_id"`
}

// Upstream is an upstream, inline on a route or listed by ID.
type Upstream struct {
	ID     string `json:"id"`
	Scheme string `json:"scheme"`
	// Nodes is either a list of {host, port, weight} or a map of
	// "host:port" to weight in APISIX; both are read into Hosts.
	Nodes json.RawMessage `json:"nodes"`
}

// Hosts returns the upstream's node addresses as written ("host:port" or
// "host").
func (u *Upstream) Hosts() []string {
	var list []struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if json.Unmarshal(u.Nodes, &list) == nil {
		out := make([]string, 0, len(list))
		for _, n := range list {
			if n.Port != 0 {
				out = append(out, fmt.Sprintf("%s:%d", n.Host, n.Port))
			} else {
				out = append(out, n.Host)
			}
		}
		return out
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(u.Nodes, &m) == nil {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return nil
}

// Key identifies a route in field paths and evidence: its id, else its
// name, else its URI.
func (r *Route) Key() string {
	switch {
	case r.ID != "":
		return r.ID
	case r.Name != "":
		return r.Name
	case r.URI != "":
		return r.URI
	}
	return strings.Join(r.URIs, ",")
}

// Paths returns uri and uris together.
func (r *Route) Paths() []string {
	if r.URI != "" {
		return append([]string{r.URI}, r.URIs...)
	}
	return r.URIs
}

// Parse reads apisix.yaml. A file that ends with the "#END" marker APISIX
// requires is fine; YAML comments are ignored anyway.
func Parse(data string) (*Config, error) {
	var c Config
	if err := yaml.Unmarshal([]byte(data), &c); err != nil {
		return nil, err
	}
	return &c, nil
}
