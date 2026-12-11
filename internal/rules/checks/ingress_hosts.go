package checks

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// ipRestrictionPlugin is the Kong plugin type that limits a route to an
// IP allowlist.
const ipRestrictionPlugin = "ip-restriction"

// kongPluginLookup resolves a plugin name the way Kong does for an
// Ingress: a KongPlugin in the Ingress's namespace first, then a
// KongClusterPlugin.
func kongPluginLookup(s *snapshot.Snapshot) func(namespace, name string) *snapshot.KongPlugin {
	namespaced := map[string]*snapshot.KongPlugin{}
	cluster := map[string]*snapshot.KongPlugin{}
	for i := range s.Spec.KongPlugins {
		k := &s.Spec.KongPlugins[i]
		if k.Kind == snapshot.KindKongClusterPlugin {
			cluster[k.Name] = k
		} else {
			namespaced[k.Namespace+"/"+k.Name] = k
		}
	}
	return func(namespace, name string) *snapshot.KongPlugin {
		if k := namespaced[namespace+"/"+name]; k != nil {
			return k
		}
		return cluster[name]
	}
}

// pluginNames splits the konghq.com/plugins annotation.
func pluginNames(ing *snapshot.Ingress) []string {
	var out []string
	for _, name := range strings.Split(ing.Annotations[annotationKongPlugins], ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// ingressHosts returns the Ingress's rule hosts, lowercased, deduplicated,
// in order of first appearance.
func ingressHosts(ing *snapshot.Ingress) []string {
	var out []string
	for _, r := range ing.Rules {
		h := strings.ToLower(r.Host)
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// internalHostParams are the params of ingress-internal-host-unrestricted.
type internalHostParams struct {
	InternalHosts []string `json:"internalHosts" doc:"host patterns that must only be reachable from allowed IPs; * matches any characters, including dots"`
}

// internalHostUnrestricted flags an Ingress that serves an internal host
// without a Kong ip-restriction plugin.
type internalHostUnrestricted struct {
	meta
	params *internalHostParams
}

func newInternalHostUnrestricted() rules.Rule {
	return internalHostUnrestricted{meta: meta{
		id:       "ingress-internal-host-unrestricted",
		category: CategoryIngress,
		severity: rules.SeverityHigh,
		modes:    ingressModes,
		description: "An Ingress serves a host matching rules.ingress-internal-host-unrestricted.params.internalHosts, " +
			"and none of the plugins in its konghq.com/plugins annotation is an enabled KongPlugin or KongClusterPlugin " +
			"of type ip-restriction. The host is then reachable from anywhere the ingress controller is.",
	}}
}

func (r internalHostUnrestricted) Params() any { return &internalHostParams{} }

func (r internalHostUnrestricted) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return nil, rules.ErrParamsRequired
	}
	params := p.(*internalHostParams)
	if len(params.InternalHosts) == 0 {
		return nil, errors.New("params: internalHosts is empty")
	}
	for i, pat := range params.InternalHosts {
		pat = strings.ToLower(pat)
		if _, err := path.Match(pat, ""); err != nil {
			return nil, fmt.Errorf("params: internalHosts[%d]: bad pattern %q", i, pat)
		}
		params.InternalHosts[i] = pat
	}
	r.params = params
	return r, nil
}

func (r internalHostUnrestricted) ParamsExample() string {
	return "internalHosts:\n  - \"*.internal.example.com\"\n  - admin.example.com\n"
}

func (r internalHostUnrestricted) internal(host string) bool {
	for _, pat := range r.params.InternalHosts {
		// The pattern is a hostname: path.Match's * stops only at "/",
		// which a host never contains, so * spans dots.
		if ok, _ := path.Match(pat, host); ok {
			return true
		}
	}
	return false
}

func (r internalHostUnrestricted) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	lookup := kongPluginLookup(s)
	var out []rules.Finding
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		var internal []string
		for _, h := range ingressHosts(ing) {
			if r.internal(h) {
				internal = append(internal, h)
			}
		}
		if len(internal) == 0 {
			continue
		}
		restricted := slices.ContainsFunc(pluginNames(ing), func(name string) bool {
			k := lookup(ing.Namespace, name)
			return k != nil && k.Plugin == ipRestrictionPlugin && !k.Disabled
		})
		if restricted {
			continue
		}
		out = append(out, rules.Finding{
			Resource:  ing.Ref(),
			FieldPath: annotationPath(annotationKongPlugins),
			Message:   "Ingress " + ing.Name + " serves internal host " + strings.Join(internal, ", ") + " with no ip-restriction plugin",
			Evidence:  map[string]string{"hosts": strings.Join(internal, ","), "plugins": ing.Annotations[annotationKongPlugins]},
		})
	}
	return out
}

// tlsHostUncovered flags a rule host that no TLS entry of its Ingress
// covers.
type tlsHostUncovered struct{ meta }

func newTLSHostUncovered() rules.Rule {
	return tlsHostUncovered{meta{
		id:       "ingress-tls-host-uncovered",
		category: CategoryIngress,
		severity: rules.SeverityMedium,
		modes:    ingressModes,
		description: "An Ingress with a tls section routes a host that none of its tls[].hosts covers. cert-manager " +
			"requests a certificate only for the listed hosts, so that host is served with a certificate for other names. " +
			"A wildcard TLS host (*.example.com) covers exactly one label. Ingresses without any tls section are not checked.",
	}}
}

// tlsCovers reports whether a TLS host covers a rule host.
func tlsCovers(tlsHost, host string) bool {
	tlsHost = strings.ToLower(tlsHost)
	if tlsHost == host {
		return true
	}
	suffix, ok := strings.CutPrefix(tlsHost, "*.")
	if !ok {
		return false
	}
	label, rest, found := strings.Cut(host, ".")
	return found && label != "" && rest == suffix
}

func (r tlsHostUncovered) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	var out []rules.Finding
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		if len(ing.TLS) == 0 {
			continue
		}
		for _, h := range ingressHosts(ing) {
			covered := slices.ContainsFunc(ing.TLS, func(t snapshot.IngressTLS) bool {
				return slices.ContainsFunc(t.Hosts, func(th string) bool { return tlsCovers(th, h) })
			})
			if covered {
				continue
			}
			out = append(out, rules.Finding{
				Resource:  ing.Ref(),
				FieldPath: "spec.rules[host=" + h + "].host",
				Message:   "Ingress " + ing.Name + " routes " + h + ", which no tls entry covers",
				Evidence:  map[string]string{"host": h, "tlsHosts": strings.Join(tlsHosts(ing), ",")},
			})
		}
	}
	return out
}

func tlsHosts(ing *snapshot.Ingress) []string {
	var out []string
	for _, t := range ing.TLS {
		out = append(out, t.Hosts...)
	}
	return out
}

// tlsSecretParams are the params of ingress-tls-secret-shared.
type tlsSecretParams struct {
	MaxHosts int `json:"maxHosts" doc:"most hosts one TLS secret may cover before the rule warns (default 1; 0 means the default)"`
}

// tlsSecretShared flags a TLS secret that covers more hosts than allowed:
// one certificate for many hosts fails to renew when any one of them
// fails validation.
type tlsSecretShared struct {
	meta
	maxHosts int
}

func newTLSSecretShared() rules.Rule {
	return tlsSecretShared{meta: meta{
		id:       "ingress-tls-secret-shared",
		category: CategoryIngress,
		severity: rules.SeverityLow,
		modes:    ingressModes,
		description: "One TLS secretName in a namespace covers more hosts than rules.ingress-tls-secret-shared.params.maxHosts " +
			"(default 1), across all Ingresses that use it. They then share one certificate, and a single host that fails DNS " +
			"or ACME validation blocks renewal for all of them.",
	}, maxHosts: 1}
}

func (r tlsSecretShared) Params() any { return &tlsSecretParams{} }

func (r tlsSecretShared) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return r, nil
	}
	params := p.(*tlsSecretParams)
	switch {
	case params.MaxHosts < 0:
		return nil, errors.New("params: maxHosts must be at least 1")
	case params.MaxHosts > 0: // 0 is "not set": keep the default
		r.maxHosts = params.MaxHosts
	}
	return r, nil
}

func (r tlsSecretShared) ParamsExample() string { return "maxHosts: 3\n" }

func (r tlsSecretShared) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	type use struct {
		first     *snapshot.Ingress
		hosts     []string
		ingresses []string
	}
	uses := map[string]*use{}
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		for _, t := range ing.TLS {
			if t.SecretName == "" {
				continue
			}
			key := ing.Namespace + "/" + t.SecretName
			u := uses[key]
			if u == nil {
				u = &use{first: ing}
				uses[key] = u
			}
			if !slices.Contains(u.ingresses, ing.Name) {
				u.ingresses = append(u.ingresses, ing.Name)
			}
			for _, h := range t.Hosts {
				if h = strings.ToLower(h); !slices.Contains(u.hosts, h) {
					u.hosts = append(u.hosts, h)
				}
			}
		}
	}
	keys := make([]string, 0, len(uses))
	for k := range uses {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []rules.Finding
	for _, key := range keys {
		u := uses[key]
		if len(u.hosts) <= r.maxHosts {
			continue
		}
		secret := key[strings.Index(key, "/")+1:]
		sort.Strings(u.hosts)
		sort.Strings(u.ingresses)
		out = append(out, rules.Finding{
			Resource:  u.first.Ref(),
			FieldPath: "spec.tls[secretName=" + secret + "]",
			Message: "TLS secret " + secret + " covers " + strconv.Itoa(len(u.hosts)) + " hosts (most allowed: " +
				strconv.Itoa(r.maxHosts) + "): " + strings.Join(u.hosts, ", "),
			Evidence: map[string]string{"secret": secret, "hosts": strings.Join(u.hosts, ","), "ingresses": strings.Join(u.ingresses, ",")},
		})
	}
	return out
}
