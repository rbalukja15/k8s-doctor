package checks

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/apisix"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// mutationMethods are the HTTP methods that change state.
var mutationMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

// apisixSource is one inspected apisix.yaml, parsed or with its error.
type apisixSource struct {
	value  *snapshot.InspectedValue
	config *apisix.Config
	err    error
}

// apisixConfigs parses every inspected value whose key matches one of the
// patterns. A value that does not parse is returned with its error.
func apisixConfigs(s *snapshot.Snapshot, keys []string) []apisixSource {
	var out []apisixSource
	for i := range s.Inspected {
		v := &s.Inspected[i]
		if !slices.ContainsFunc(keys, func(p string) bool { ok, _ := path.Match(p, v.Key); return ok }) {
			continue
		}
		c, err := apisix.Parse(v.Value)
		out = append(out, apisixSource{value: v, config: c, err: err})
	}
	return out
}

// routeSegment names route i in a field path: routes[id=<key>], or
// routes[<index>] when another route has the same key (routes without id
// or name often share a URI).
func routeSegment(routes []apisix.Route, i int) string {
	key := routes[i].Key()
	for j := range routes {
		if j != i && routes[j].Key() == key {
			return fmt.Sprintf("routes[%d]", i)
		}
	}
	return "routes[id=" + key + "]"
}

func (src apisixSource) ref() snapshot.ResourceRef {
	return snapshot.ResourceRef{Kind: "ConfigMap", Namespace: src.value.Namespace, Name: src.value.ConfigMap}
}

// mutationParams are the params of apisix-mutation-route-unscoped.
type mutationParams struct {
	AuthzPlugin      string   `json:"authzPlugin" doc:"the authorization plugin whose permissions are checked, e.g. authz-keycloak"`
	PermissionsField string   `json:"permissionsField" doc:"the plugin's field that lists permissions (default permissions)"`
	ScopeSeparator   string   `json:"scopeSeparator" doc:"separator between resource and scope in a permission (default #)"`
	ConfigKeys       []string `json:"configKeys" doc:"inspected ConfigMap keys that hold apisix.yaml (default [apisix.yaml]); the keys must also be in inspect.configMapKeys"`
}

// mutationRouteUnscoped flags an APISIX route that accepts a mutation
// method while its authorization plugin only grants permissions for other
// scopes, so a reader can write.
type mutationRouteUnscoped struct {
	meta
	params *mutationParams
}

func newMutationRouteUnscoped() rules.Rule {
	return mutationRouteUnscoped{meta: meta{
		id:       "apisix-mutation-route-unscoped",
		category: CategoryGateway,
		severity: rules.SeverityHigh,
		modes:    []snapshot.Mode{snapshot.ModeManifest},
		description: "An APISIX route (from an inspected apisix.yaml ConfigMap key) accepts POST, PUT, PATCH or DELETE, " +
			"explicitly or by listing no methods, and uses the configured authorization plugin, but no permission names " +
			"a scope for that method: permissions scoped only to #GET let anyone with read access write. A permission " +
			"without a scope covers every method; scopes are compared to method names, several may be listed with commas " +
			"(res#GET,POST), and a scope that is not a method name (res#write) covers nothing. An empty permissions list " +
			"covers nothing. A plugin switched off with _meta.disable is skipped. Routes without id or name are named by " +
			"their index when their URI is not unique. Plugins from the route's plugin_config_id count; plugins from a service_id " +
			"are not followed, and a plugin config with no permissions list (lazy_load_paths) is not judged. An apisix.yaml " +
			"that does not parse is reported too. Needs params, and " +
			"the ConfigMap key must be listed in inspect.configMapKeys.",
	}}
}

func (r mutationRouteUnscoped) Params() any { return &mutationParams{} }

func (r mutationRouteUnscoped) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return nil, rules.ErrParamsRequired
	}
	params := *p.(*mutationParams)
	if params.AuthzPlugin == "" {
		return nil, errors.New("params: authzPlugin is required")
	}
	if params.PermissionsField == "" {
		params.PermissionsField = "permissions"
	}
	if params.ScopeSeparator == "" {
		params.ScopeSeparator = "#"
	}
	if len(params.ConfigKeys) == 0 {
		params.ConfigKeys = []string{"apisix.yaml"}
	}
	for i, k := range params.ConfigKeys {
		if _, err := path.Match(k, ""); err != nil {
			return nil, fmt.Errorf("params: configKeys[%d]: bad pattern %q", i, k)
		}
	}
	r.params = &params
	return r, nil
}

func (r mutationRouteUnscoped) ParamsExample() string {
	return "authzPlugin: authz-keycloak\n"
}

func (r mutationRouteUnscoped) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	var out []rules.Finding
	for _, src := range apisixConfigs(s, r.params.ConfigKeys) {
		field := "data[" + src.value.Key + "]"
		if src.err != nil {
			out = append(out, rules.Finding{
				Resource:  src.ref(),
				FieldPath: field,
				Message:   "ConfigMap " + src.value.ConfigMap + " key " + src.value.Key + " is not valid apisix.yaml: " + src.err.Error(),
				Evidence:  map[string]string{"key": src.value.Key, "error": src.err.Error()},
			})
			continue
		}
		for i := range src.config.Routes {
			route := &src.config.Routes[i]
			raw, ok := src.config.Plugins(route)[r.params.AuthzPlugin]
			if !ok || disabled(raw) {
				continue
			}
			perms, ok := permissions(raw, r.params.PermissionsField)
			if !ok {
				// No permissions list: the plugin decides some other way
				// (authz-keycloak's lazy_load_paths, for one), which this
				// rule cannot judge.
				continue
			}
			missing := r.uncovered(route, perms)
			if len(missing) == 0 {
				continue
			}
			out = append(out, rules.Finding{
				Resource:  src.ref(),
				FieldPath: field + "." + routeSegment(src.config.Routes, i) + ".plugins." + r.params.AuthzPlugin + "." + r.params.PermissionsField,
				Message: "APISIX route " + route.Key() + " (" + strings.Join(route.Paths(), ", ") + ") accepts " +
					strings.Join(missing, ", ") + " but " + r.params.AuthzPlugin + " grants no permission for it",
				Evidence: map[string]string{
					"route": route.Key(), "uris": strings.Join(route.Paths(), ","),
					"methods": strings.Join(missing, ","), "permissions": strings.Join(perms, ","),
				},
			})
		}
	}
	return out
}

// uncovered returns the mutation methods the route accepts that no
// permission scope covers.
func (r mutationRouteUnscoped) uncovered(route *apisix.Route, perms []string) []string {
	accepted := mutationMethods
	if len(route.Methods) > 0 {
		accepted = nil
		for _, m := range mutationMethods {
			if slices.ContainsFunc(route.Methods, func(x string) bool { return strings.EqualFold(x, m) }) {
				accepted = append(accepted, m)
			}
		}
	}
	var missing []string
	for _, m := range accepted {
		covered := slices.ContainsFunc(perms, func(p string) bool {
			_, scopes, scoped := strings.Cut(p, r.params.ScopeSeparator)
			return !scoped || slices.ContainsFunc(strings.Split(scopes, ","), func(sc string) bool {
				return strings.EqualFold(strings.TrimSpace(sc), m)
			})
		})
		if !covered {
			missing = append(missing, m)
		}
	}
	return missing
}

// disabled reports whether the plugin config switches the plugin off with
// _meta.disable.
func disabled(raw json.RawMessage) bool {
	var cfg struct {
		Meta struct {
			Disable bool `json:"disable"`
		} `json:"_meta"`
	}
	return json.Unmarshal(raw, &cfg) == nil && cfg.Meta.Disable
}

// permissions reads the list of strings in the plugin config field, and
// false when the field is absent or not such a list.
func permissions(raw json.RawMessage, field string) ([]string, bool) {
	var cfg map[string]json.RawMessage
	if json.Unmarshal(raw, &cfg) != nil {
		return nil, false
	}
	var out []string
	if f, ok := cfg[field]; !ok || json.Unmarshal(f, &out) != nil {
		return nil, false
	}
	return out, true
}
