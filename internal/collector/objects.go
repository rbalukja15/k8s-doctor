package collector

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// lastApplied holds a whole object as JSON, Secret data included when the
// object was a Secret applied with kubectl apply (ADR-0003, rule 5).
const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// maxObjectSpec is the largest generic spec kept (ADR-0003, rule 8).
const maxObjectSpec = 64 << 10

// metadataOnlyKinds hold credentials in spec and are kept as metadata
// only (ADR-0003, rule 7), keyed by group and kind.
var metadataOnlyKinds = map[string]bool{
	"configuration.konghq.com/KongCredential": true,
}

// annotations returns m without the annotations that are never kept.
func annotations(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		switch {
		case k == lastApplied:
		case credentialKey(annotationName(k)):
			out[k] = redacted
		default:
			out[k] = scrubString(v)
		}
	}
	return nonEmpty(out)
}

// annotationName is the part of an annotation key after its prefix, so
// "example.com/auth-token" is judged on "auth-token" and a domain that
// happens to contain a marker does not redact every annotation under it.
func annotationName(key string) string {
	return key[strings.LastIndex(key, "/")+1:]
}

// Ingress normalizes a networking.k8s.io/v1 Ingress.
func Ingress(i *networkingv1.Ingress) snapshot.Ingress {
	out := snapshot.Ingress{ObjectMeta: objectMeta(i.ObjectMeta), Annotations: annotations(i.Annotations)}
	if i.Spec.IngressClassName != nil {
		out.IngressClassName = *i.Spec.IngressClassName
	}
	if b := i.Spec.DefaultBackend; b != nil {
		ib := ingressBackend(b)
		out.DefaultBackend = &ib
	}
	for _, r := range i.Spec.Rules {
		rule := snapshot.IngressRule{Host: r.Host}
		if r.HTTP != nil {
			for _, p := range r.HTTP.Paths {
				ip := snapshot.IngressPath{Path: p.Path, Backend: ingressBackend(&p.Backend)}
				if p.PathType != nil {
					ip.PathType = string(*p.PathType)
				}
				rule.Paths = append(rule.Paths, ip)
			}
		}
		out.Rules = append(out.Rules, rule)
	}
	for _, t := range i.Spec.TLS {
		out.TLS = append(out.TLS, snapshot.IngressTLS{Hosts: t.Hosts, SecretName: t.SecretName})
	}
	return out
}

func ingressBackend(b *networkingv1.IngressBackend) snapshot.IngressBackend {
	if b.Service == nil {
		return snapshot.IngressBackend{}
	}
	out := snapshot.IngressBackend{Service: b.Service.Name, Port: b.Service.Port.Name}
	if b.Service.Port.Number != 0 {
		out.Port = strconv.Itoa(int(b.Service.Port.Number))
	}
	return out
}

// NetworkPolicy normalizes a networking.k8s.io/v1 NetworkPolicy.
func NetworkPolicy(n *networkingv1.NetworkPolicy) snapshot.NetworkPolicy {
	out := snapshot.NetworkPolicy{ObjectMeta: objectMeta(n.ObjectMeta), PodSelector: *labelSelector(&n.Spec.PodSelector)}
	for _, t := range n.Spec.PolicyTypes {
		out.PolicyTypes = append(out.PolicyTypes, string(t))
	}
	for _, r := range n.Spec.Ingress {
		out.Ingress = append(out.Ingress, networkPolicyRule(r.From, r.Ports))
	}
	for _, r := range n.Spec.Egress {
		out.Egress = append(out.Egress, networkPolicyRule(r.To, r.Ports))
	}
	return out
}

func networkPolicyRule(peers []networkingv1.NetworkPolicyPeer, ports []networkingv1.NetworkPolicyPort) snapshot.NetworkPolicyRule {
	var out snapshot.NetworkPolicyRule
	for _, p := range peers {
		peer := snapshot.NetworkPolicyPeer{PodSelector: labelSelector(p.PodSelector), NamespaceSelector: labelSelector(p.NamespaceSelector)}
		if p.IPBlock != nil {
			peer.IPBlock = &snapshot.IPBlock{CIDR: p.IPBlock.CIDR, Except: p.IPBlock.Except}
		}
		out.Peers = append(out.Peers, peer)
	}
	for _, p := range ports {
		port := snapshot.NetworkPolicyPort{EndPort: p.EndPort}
		if p.Protocol != nil {
			port.Protocol = string(*p.Protocol)
		}
		if p.Port != nil {
			port.Port = intOrString(*p.Port)
		}
		out.Ports = append(out.Ports, port)
	}
	return out
}

func intOrString(v intstr.IntOrString) string {
	if v.Type == intstr.Int {
		return strconv.Itoa(int(v.IntVal))
	}
	return v.StrVal
}

// labelSelector keeps a selector as written; nil stays nil.
func labelSelector(s *metav1.LabelSelector) *snapshot.LabelSelector {
	if s == nil {
		return nil
	}
	out := &snapshot.LabelSelector{MatchLabels: nonEmpty(s.MatchLabels)}
	for _, e := range s.MatchExpressions {
		out.MatchExpressions = append(out.MatchExpressions, snapshot.LabelSelectorRequirement{Key: e.Key, Operator: string(e.Operator), Values: e.Values})
	}
	return out
}

// sealedSecret decodes a SealedSecret keeping metadata, scope, template
// metadata and key names. Ciphertext and template data are discarded while
// decoding (ADR-0003, rule 2).
type sealedSecret struct {
	metav1.ObjectMeta `json:"metadata"`
	Spec              struct {
		EncryptedData map[string]*discard `json:"encryptedData"`
		Template      struct {
			Metadata metav1.ObjectMeta   `json:"metadata"`
			Type     string              `json:"type"`
			Data     map[string]*discard `json:"data"`
		} `json:"template"`
	} `json:"spec"`
}

func (s *sealedSecret) normalize() snapshot.SealedSecret {
	out := snapshot.SealedSecret{
		ObjectMeta: objectMeta(s.ObjectMeta),
		Scope:      snapshot.SealedScopeStrict,
		Template: snapshot.SealedSecretTemplate{
			Name: s.Spec.Template.Metadata.Name, Namespace: s.Spec.Template.Metadata.Namespace,
			Type: s.Spec.Template.Type, Labels: nonEmpty(s.Spec.Template.Metadata.Labels),
		},
		Keys: sortedKeys(s.Spec.EncryptedData),
	}
	switch {
	case s.Annotations["sealedsecrets.bitnami.com/cluster-wide"] == "true":
		out.Scope = snapshot.SealedScopeClusterWide
	case s.Annotations["sealedsecrets.bitnami.com/namespace-wide"] == "true":
		out.Scope = snapshot.SealedScopeNamespaceWide
	}
	return out
}

// kongPlugin decodes a KongPlugin or KongClusterPlugin keeping config key
// names only.
type kongPlugin struct {
	metav1.ObjectMeta `json:"metadata"`
	Plugin            string              `json:"plugin"`
	Disabled          bool                `json:"disabled"`
	Config            map[string]*discard `json:"config"`
}

func (k *kongPlugin) normalize(kind string) snapshot.KongPlugin {
	meta := snapshot.ObjectMeta{Name: k.Name, Labels: nonEmpty(k.Labels)}
	if kind == snapshot.KindKongPlugin {
		meta = objectMeta(k.ObjectMeta)
	}
	return snapshot.KongPlugin{Kind: kind, ObjectMeta: meta, Plugin: k.Plugin, Disabled: k.Disabled, ConfigKeys: sortedKeys(k.Config)}
}

func sortedKeys(m map[string]*discard) []string {
	keys := mergeKeys(m)
	sort.Strings(keys)
	return keys
}

// genericObject is any other object, decoded only as far as ADR-0003
// keeps it: top-level fields other than these four are never read.
type genericObject struct {
	APIVersion        string `json:"apiVersion"`
	Kind              string `json:"kind"`
	metav1.ObjectMeta `json:"metadata"`
	Spec              json.RawMessage `json:"spec"`
}

func (g *genericObject) normalize(group string) snapshot.Object {
	out := snapshot.Object{
		APIVersion: g.APIVersion, Kind: g.Kind,
		// Whether an unknown kind is namespaced is not known, so the
		// namespace is kept as written, not defaulted.
		ObjectMeta:  snapshot.ObjectMeta{Name: g.Name, Namespace: g.Namespace, Labels: nonEmpty(g.Labels)},
		Annotations: annotations(g.Annotations),
	}
	switch {
	case metadataOnlyKinds[group+"/"+g.Kind]:
		out.Note = "spec not kept: this kind holds credentials"
	case len(bytes.TrimSpace(g.Spec)) == 0 || bytes.Equal(bytes.TrimSpace(g.Spec), []byte("null")):
	default:
		spec, err := sanitizeSpec(g.Spec)
		switch {
		case err != nil:
			out.Note = "spec not kept: " + err.Error()
		case len(spec) > maxObjectSpec:
			out.Note = "spec not kept: larger than 64 KiB"
		default:
			out.Spec = spec
		}
	}
	return out
}

// sanitizeSpec applies ADR-0003 rules 4 and 6 to a generic spec: env
// literal values are dropped and credential-looking keys redacted.
func sanitizeSpec(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(sanitize(v))
}

const redacted = "[REDACTED]"

// sanitize applies ADR-0003 rules 4 and 6 to a decoded spec, in place:
//   - a credential-looking key is redacted whatever its value's type;
//   - under an env-like key or a parameters key, a list entry with both
//     name and value loses its value, and a map keeps only its keys; other
//     {name, value} lists (HTTPRoute header matches) are routing data and
//     are kept;
//   - Helm values blobs are redacted;
//   - URLs lose their userinfo and credential-looking query values.
func sanitize(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			switch {
			case child == nil:
			case credentialKey(k), credentialMarker(normalizeKey(k)) && !isString(child):
				// A *name key names an object, so it is kept, but only
				// when it holds a plain name.
				t[k] = redacted
			case k == "helm":
				if h, ok := child.(map[string]any); ok {
					for _, blob := range []string{"values", "valuesObject"} {
						if _, ok := h[blob]; ok {
							h[blob] = redacted
						}
					}
				}
				t[k] = sanitize(child)
			case envKey(k) || k == "parameters":
				switch c := child.(type) {
				case map[string]any:
					for name := range c {
						c[name] = redacted
					}
					continue
				case []any:
					for _, e := range c {
						if m, ok := e.(map[string]any); ok {
							if _, hasName := m["name"]; hasName {
								delete(m, "value")
							}
						}
					}
				}
				t[k] = sanitize(child)
			default:
				t[k] = sanitize(child)
			}
		}
	case []any:
		for i, e := range t {
			t[i] = sanitize(e)
		}
	case string:
		return scrubString(t)
	}
	return v
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

// envKeys are the keys that hold environment variables, lowercased.
// An explicit list: a prefix match would take envoy settings too.
var envKeys = map[string]bool{
	"env": true, "envs": true, "extraenv": true, "extraenvs": true, "envvars": true,
	"extraenvvars": true, "environment": true, "environmentvariables": true,
}

func envKey(key string) bool { return envKeys[normalizeKey(key)] }

var (
	urlUserinfo     = regexp.MustCompile(`(://)[^/@\s?#]+@`)
	credentialQuery = regexp.MustCompile(`([?&;]([^=&;#\s]+)=)[^&;#\s]*`)
)

// scrubString removes the credentials a URL can carry: the userinfo
// (https://user:pass@host) and query values whose names look like
// credentials (?token=x).
func scrubString(s string) string {
	if !strings.Contains(s, "://") && !strings.Contains(s, "?") {
		return s
	}
	s = urlUserinfo.ReplaceAllString(s, "${1}"+redacted+"@")
	return credentialQuery.ReplaceAllStringFunc(s, func(m string) string {
		sub := credentialQuery.FindStringSubmatch(m)
		if credentialKey(sub[2]) || strings.EqualFold(sub[2], "key") || strings.EqualFold(sub[2], "sig") {
			return sub[1] + redacted
		}
		return m
	})
}

// credentialKey reports whether a map key names a credential, on the same
// markers the LLM layer redacts on plus two (ADR-0003, rule 6). A key that
// ends in "name" (secretName, tokenSecretName) names an object and is kept.
func credentialKey(key string) bool {
	k := normalizeKey(key)
	return !strings.HasSuffix(k, "name") && credentialMarker(k)
}

// normalizeKey lowercases a key and drops "_" and "-".
func normalizeKey(key string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(key))
}

// credentialMarkers are matched inside a normalized key; credentialExact
// only as the whole key, since "auth" inside a key also matches
// oauthIssuerURL.
var (
	credentialMarkers = []string{
		"apikey", "token", "password", "passwd", "passphrase", "secret", "authorization", "bearer",
		"credential", "accesskey", "privatekey", "signingkey", "sshkey", "psk", "dsn", "connectionstring",
	}
	credentialExact = map[string]bool{"auth": true, "basicauth": true}
)

// credentialMarker reports whether a normalized key looks like a
// credential, ignoring the *name exception.
func credentialMarker(k string) bool {
	if credentialExact[k] {
		return true
	}
	for _, marker := range credentialMarkers {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}
