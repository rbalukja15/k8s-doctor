package checks

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/apisix"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// upstreamSources are the params every upstream rule shares: where
// upstream addresses are read from.
type upstreamSources struct {
	URLKeys    []string `json:"urlKeys" doc:"inspected ConfigMap keys that hold one upstream URL each (default [*_URL])"`
	APISIXKeys []string `json:"apisixKeys" doc:"inspected ConfigMap keys that hold apisix.yaml (default [apisix.yaml])"`
}

func (u *upstreamSources) defaults() {
	if len(u.URLKeys) == 0 {
		u.URLKeys = []string{"*_URL"}
	}
	if len(u.APISIXKeys) == 0 {
		u.APISIXKeys = []string{"apisix.yaml"}
	}
}

// upstream is one upstream address found in the gateway config.
type upstream struct {
	source *snapshot.InspectedValue
	field  string
	// written is the address as written, placeholders included.
	written string
	scheme  string
	host    string
	// unresolved is the reason a placeholder in the address could not be
	// filled ("secret" or "unknown"), or "".
	unresolved string
}

func (u *upstream) ref() snapshot.ResourceRef {
	return snapshot.ResourceRef{Kind: "ConfigMap", Namespace: u.source.Namespace, Name: u.source.ConfigMap}
}

func matchesAny(patterns []string, key string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, key); return ok })
}

// fill replaces the resolved placeholders of v in s, and returns the
// reason of the first one it could not fill.
func fill(v *snapshot.InspectedValue, s string) (string, string) {
	unresolved := ""
	for _, p := range v.Placeholders {
		token := "${" + p.Name + "}"
		if !strings.Contains(s, token) {
			continue
		}
		if p.Unresolved != "" {
			if unresolved == "" {
				unresolved = p.Unresolved
			}
			continue
		}
		s = strings.ReplaceAll(s, token, p.Value)
	}
	if unresolved == "" && strings.Contains(s, "${") {
		// A placeholder the collector did not list: nothing to resolve it by.
		unresolved = snapshot.UnresolvedUnknown
	}
	return s, unresolved
}

// httpOrUnknownScheme reports whether a value as written is an http(s)
// URL or might be one: its scheme is http, https, or itself a placeholder.
// A value with no "://" is kept for the URL parse to judge.
func httpOrUnknownScheme(v string) bool {
	scheme, _, ok := strings.Cut(strings.TrimSpace(v), "://")
	if !ok || strings.Contains(scheme, "${") {
		return true
	}
	scheme = strings.ToLower(scheme)
	return scheme == "http" || scheme == "https"
}

// upstreams lists the upstream addresses of the inspected URL values and
// APISIX configs.
func upstreams(s *snapshot.Snapshot, src upstreamSources) []upstream {
	var out []upstream
	for i := range s.Inspected {
		v := &s.Inspected[i]
		if !matchesAny(src.URLKeys, v.Key) {
			continue
		}
		if !httpOrUnknownScheme(v.Value) {
			continue // redis://, postgres://: a backing service, not a gateway upstream
		}
		filled, unresolved := fill(v, v.Value)
		u := upstream{source: v, field: "data[" + v.Key + "]", written: v.Value, unresolved: unresolved}
		if unresolved == "" {
			parsed, err := url.Parse(strings.TrimSpace(filled))
			if err != nil || parsed.Host == "" {
				continue // not a URL: nothing to check
			}
			if sc := strings.ToLower(parsed.Scheme); sc != "http" && sc != "https" {
				continue // redis://, postgres://: a backing service, not a gateway upstream
			}
			u.scheme, u.host = parsed.Scheme, strings.ToLower(parsed.Hostname())
		}
		out = append(out, u)
	}
	for _, c := range apisixConfigs(s, src.APISIXKeys) {
		if c.err != nil {
			continue // apisix-mutation-route-unscoped reports it
		}
		add := func(field string, up *apisix.Upstream) {
			scheme := up.Scheme
			if scheme == "" {
				scheme = "http"
			}
			nodes := up.Hosts()
			for j, node := range nodes {
				seg := "[" + node + "]"
				if slices.Index(nodes, node) != j {
					seg = fmt.Sprintf("[%d]", j) // the same node listed twice
				}
				filled, unresolved := fill(c.value, node)
				u := upstream{source: c.value, field: field + seg, written: node, scheme: scheme, unresolved: unresolved}
				if unresolved == "" {
					if u.host = hostOnly(filled); u.host == "" {
						continue // ":80" or an empty placeholder: no host to check
					}
				}
				out = append(out, u)
			}
		}
		base := "data[" + c.value.Key + "]"
		for i := range c.config.Routes {
			if r := &c.config.Routes[i]; r.Upstream != nil {
				add(base+"."+routeSegment(c.config.Routes, i)+".upstream.nodes", r.Upstream)
			}
		}
		for i := range c.config.Upstreams {
			up := &c.config.Upstreams[i]
			seg := "upstreams[id=" + up.ID + "]"
			if up.ID == "" || slices.IndexFunc(c.config.Upstreams, func(o apisix.Upstream) bool { return o.ID == up.ID }) != i {
				seg = fmt.Sprintf("upstreams[%d]", i)
			}
			add(base+"."+seg+".nodes", up)
		}
	}
	return out
}

// loopback reports whether host is the pod itself (a sidecar), which is
// neither a Service nor an external dependency.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		hostport = h
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]"))
}

// inCluster reports whether host names a Service, and which: a short name
// is in the namespace of the config (localhost is not a Service), svc.ns when ns is a namespace the
// output knows, and svc.ns.svc[.cluster.local] always.
func inCluster(host, configNamespace string, namespaces map[string]bool) (svc, ns string, ok bool) {
	if net.ParseIP(host) != nil || host == "localhost" || host == "" {
		return "", "", false
	}
	host = strings.TrimSuffix(strings.TrimSuffix(host, "."), ".cluster.local")
	parts := strings.Split(host, ".")
	switch {
	case len(parts) == 1:
		return parts[0], configNamespace, true
	case len(parts) == 3 && parts[2] == "svc":
		return parts[0], parts[1], true
	case len(parts) == 2 && namespaces[parts[1]]:
		return parts[0], parts[1], true
	}
	return "", "", false
}

func knownNamespaces(s *snapshot.Snapshot) map[string]bool {
	out := map[string]bool{}
	for _, n := range s.Spec.Namespaces {
		out[n.Name] = true
	}
	for _, w := range s.Spec.Workloads {
		out[w.Namespace] = true
	}
	for _, svc := range s.Spec.Services {
		out[svc.Namespace] = true
	}
	for _, c := range s.Spec.ConfigMaps {
		out[c.Namespace] = true
	}
	return out
}

// upstreamRule holds what the upstream rules share.
type upstreamRule struct {
	meta
	src upstreamSources
}

func (r upstreamRule) Params() any { return &upstreamSources{} }

func (r upstreamRule) ParamsExample() string {
	return "urlKeys: [\"*_URL\", \"*_ENDPOINT\"]\napisixKeys: [apisix.yaml]\n"
}

func (r upstreamRule) configure(p any) (upstreamRule, error) {
	if p != nil {
		r.src = *p.(*upstreamSources)
	}
	r.src.defaults()
	return r, r.src.validate()
}

// validate rejects a bad glob, which would otherwise match nothing and
// turn the rule off without a sign.
func (u *upstreamSources) validate() error {
	for _, set := range []struct {
		name string
		keys []string
	}{{"urlKeys", u.URLKeys}, {"apisixKeys", u.APISIXKeys}} {
		for i, k := range set.keys {
			if _, err := path.Match(k, ""); err != nil {
				return fmt.Errorf("params: %s[%d]: bad pattern %q", set.name, i, k)
			}
		}
	}
	return nil
}

// upstreamServiceMissing flags an in-cluster upstream host with no Service.
type upstreamServiceMissing struct{ upstreamRule }

func newUpstreamServiceMissing() rules.Rule {
	r := upstreamServiceMissing{upstreamRule{meta: meta{
		id:       "upstream-service-missing",
		category: CategoryGateway,
		severity: rules.SeverityHigh,
		modes:    []snapshot.Mode{snapshot.ModeManifest},
		description: "A gateway upstream (an inspected *_URL value, or an APISIX upstream node) names an in-cluster host " +
			"with no Service of that name in the output: a short name (same namespace as the config), svc.ns for a " +
			"namespace in the output, or svc.ns.svc[.cluster.local]. A typo here is a 503 at runtime. Other hosts are " +
			"left to upstream-unverified.",
	}}}
	r.src.defaults()
	return r
}

func (r upstreamServiceMissing) WithParams(p any) (rules.Rule, error) {
	c, err := r.configure(p)
	return upstreamServiceMissing{c}, err
}

func (r upstreamServiceMissing) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	services := map[string]bool{}
	for _, svc := range s.Spec.Services {
		services[svc.Namespace+"/"+svc.Name] = true
	}
	namespaces := knownNamespaces(s)
	var out []rules.Finding
	for _, u := range upstreams(s, r.src) {
		if u.unresolved != "" {
			continue
		}
		svc, ns, ok := inCluster(u.host, u.source.Namespace, namespaces)
		if !ok || services[ns+"/"+svc] {
			continue
		}
		out = append(out, rules.Finding{
			Resource:  u.ref(),
			FieldPath: u.field,
			Message:   "upstream host " + u.host + " names Service " + ns + "/" + svc + ", which is not in the output",
			Evidence:  map[string]string{"host": u.host, "service": svc, "namespace": ns},
		})
	}
	return out
}

// upstreamUnverified reports the upstreams the tool cannot check: hosts
// outside the output, and addresses filled from Secrets or unknown sources.
type upstreamUnverified struct{ upstreamRule }

func newUpstreamUnverified() rules.Rule {
	r := upstreamUnverified{upstreamRule{meta: meta{
		id:       "upstream-unverified",
		category: CategoryGateway,
		severity: rules.SeverityLow,
		modes:    []snapshot.Mode{snapshot.ModeManifest},
		description: "A gateway upstream that cannot be checked against the output: an external host (an external " +
			"dependency, unverified), or an address with a ${VAR} filled from a Secret or from a source whose value is " +
			"not known. Values from Secrets are never read, so they are listed, not guessed. Low on purpose: it is an " +
			"inventory of what to verify by hand; disable it if that is noise.",
	}}}
	r.src.defaults()
	return r
}

func (r upstreamUnverified) WithParams(p any) (rules.Rule, error) {
	c, err := r.configure(p)
	return upstreamUnverified{c}, err
}

func (r upstreamUnverified) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	namespaces := knownNamespaces(s)
	var out []rules.Finding
	for _, u := range upstreams(s, r.src) {
		var why string
		switch {
		case u.unresolved == snapshot.UnresolvedSecret:
			why = "its address comes from a Secret"
		case u.unresolved != "":
			why = "its address has a placeholder whose value is not known"
		default:
			if _, _, ok := inCluster(u.host, u.source.Namespace, namespaces); ok || loopback(u.host) {
				continue
			}
			why = "host " + u.host + " is outside the output (external dependency)"
		}
		out = append(out, rules.Finding{
			Resource:  u.ref(),
			FieldPath: u.field,
			Message:   "upstream " + u.written + " is unverified: " + why,
			Evidence:  map[string]string{"upstream": u.written, "reason": why},
		})
	}
	return out
}

// inClusterHost maps a public hostname to the Service behind it.
type inClusterHost struct {
	Host    string `json:"host"`
	Service string `json:"service"`
}

type internalHTTPSParams struct {
	InClusterHosts []inClusterHost `json:"inClusterHosts" doc:"public hostnames served by an in-cluster Service: {host, service: svc.ns}"`
	URLKeys        []string        `json:"urlKeys" doc:"inspected ConfigMap keys that hold one upstream URL each (default [*_URL])"`
	APISIXKeys     []string        `json:"apisixKeys" doc:"inspected ConfigMap keys that hold apisix.yaml (default [apisix.yaml])"`
}

// gatewayInternalHTTPS flags a gateway that reaches an in-cluster service
// through its public HTTPS hostname.
type gatewayInternalHTTPS struct {
	meta
	hosts []inClusterHost
	src   upstreamSources
}

func newGatewayInternalHTTPS() rules.Rule {
	return gatewayInternalHTTPS{meta: meta{
		id:       "gateway-internal-https",
		category: CategoryGateway,
		severity: rules.SeverityMedium,
		modes:    []snapshot.Mode{snapshot.ModeManifest},
		description: "A gateway upstream uses https:// with a public hostname that params.inClusterHosts maps to an " +
			"in-cluster Service. The call leaves the cluster and comes back through the ingress, and gateway images " +
			"often do not trust public CAs (\"unable to get local issuer certificate\"). Use the in-cluster http://svc.ns " +
			"URL instead. Needs params.",
	}}
}

func (r gatewayInternalHTTPS) Params() any { return &internalHTTPSParams{} }

func (r gatewayInternalHTTPS) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return nil, rules.ErrParamsRequired
	}
	params := *p.(*internalHTTPSParams)
	if len(params.InClusterHosts) == 0 {
		return nil, errors.New("params: inClusterHosts is empty")
	}
	for i, h := range params.InClusterHosts {
		if h.Host == "" || !strings.Contains(h.Service, ".") {
			return nil, fmt.Errorf("params: inClusterHosts[%d]: host and service (svc.ns) are required", i)
		}
		params.InClusterHosts[i].Host = strings.ToLower(h.Host)
	}
	r.hosts = params.InClusterHosts
	r.src = upstreamSources{URLKeys: params.URLKeys, APISIXKeys: params.APISIXKeys}
	r.src.defaults()
	return r, r.src.validate()
}

func (r gatewayInternalHTTPS) ParamsExample() string {
	return "inClusterHosts:\n  - {host: auth.example.com, service: keycloak.auth}\n"
}

func (r gatewayInternalHTTPS) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	var out []rules.Finding
	for _, u := range upstreams(s, r.src) {
		if u.unresolved != "" || !strings.EqualFold(u.scheme, "https") {
			continue
		}
		i := slices.IndexFunc(r.hosts, func(h inClusterHost) bool { return h.Host == u.host })
		if i < 0 {
			continue
		}
		svc := r.hosts[i].Service
		out = append(out, rules.Finding{
			Resource:  u.ref(),
			FieldPath: u.field,
			Message:   "upstream " + u.written + " reaches in-cluster Service " + svc + " through its public HTTPS host; use the in-cluster Service over http (http://" + svc + " on its port)",
			Evidence:  map[string]string{"host": u.host, "service": svc, "suggested": "http://" + svc},
		})
	}
	return out
}
