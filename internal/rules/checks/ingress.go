package checks

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// Annotations the ingress rules read.
const (
	annotationIngressClass  = "kubernetes.io/ingress.class"
	annotationClusterIssuer = "cert-manager.io/cluster-issuer"
	annotationIssuer        = "cert-manager.io/issuer"
	annotationKongPlugins   = "konghq.com/plugins"
)

// ingressModes: the cluster collector does not list Ingresses or Kong
// plugins yet (#43), so in cluster mode these rules are reported as not run
// rather than passing on data they never saw.
var ingressModes = []snapshot.Mode{snapshot.ModeManifest}

// annotationPath is the manifest field path of an annotation.
func annotationPath(key string) string {
	return "metadata.annotations[" + key + "]"
}

// ingressClass returns the Ingress's class: spec.ingressClassName, or the
// legacy annotation.
func ingressClass(i *snapshot.Ingress) string {
	if i.IngressClassName != "" {
		return i.IngressClassName
	}
	return i.Annotations[annotationIngressClass]
}

// issuerParams are the params of ingress-issuer-mismatch.
type issuerParams struct {
	IssuerByClass map[string]string `json:"issuerByClass" doc:"ingress class to the cert-manager issuer its Ingresses must use"`
}

// issuerMismatch flags an Ingress whose cert-manager issuer is not the one
// configured for its ingress class: a certificate requested through the
// wrong controller's issuer is never validated, or is issued for the wrong
// edge.
type issuerMismatch struct {
	meta
	params *issuerParams
}

func newIssuerMismatch() rules.Rule {
	return issuerMismatch{meta: meta{
		id:       "ingress-issuer-mismatch",
		category: CategoryIngress,
		severity: rules.SeverityHigh,
		modes:    ingressModes,
		description: "An Ingress on an ingress class uses a cert-manager issuer other than the one configured for that class " +
			"(rules.ingress-issuer-mismatch.params.issuerByClass), or has TLS and no issuer annotation at all. " +
			"This is a common copy-paste mistake between tenants on different ingress controllers: the certificate " +
			"is requested through an issuer whose HTTP-01 solver answers on the other controller, so validation never succeeds.",
	}}
}

func (r issuerMismatch) Params() any { return &issuerParams{} }

func (r issuerMismatch) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return nil, rules.ErrParamsRequired
	}
	params := p.(*issuerParams)
	if len(params.IssuerByClass) == 0 {
		return nil, errors.New("params: issuerByClass is empty")
	}
	r.params = params
	return r, nil
}

func (r issuerMismatch) ParamsExample() string {
	return "issuerByClass:\n  kong-public: letsencrypt-public\n  kong-internal: internal-ca\n"
}

func (r issuerMismatch) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	var out []rules.Finding
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		class := ingressClass(ing)
		allowed, mapped := r.params.IssuerByClass[class]
		if !mapped {
			continue // a class nobody configured cannot be judged
		}
		key, issuer := annotationClusterIssuer, ing.Annotations[annotationClusterIssuer]
		if issuer == "" && ing.Annotations[annotationIssuer] != "" {
			key, issuer = annotationIssuer, ing.Annotations[annotationIssuer]
		}
		switch {
		case issuer == "" && len(ing.TLS) > 0:
			out = append(out, rules.Finding{
				Resource:  ing.Ref(),
				FieldPath: annotationPath(annotationClusterIssuer),
				Message:   "Ingress " + ing.Name + " on class " + class + " has TLS but no cert-manager issuer annotation; expected " + allowed,
				Evidence:  map[string]string{"class": class, "issuer": "", "allowedIssuer": allowed},
			})
		case issuer != "" && issuer != allowed:
			out = append(out, rules.Finding{
				Resource:  ing.Ref(),
				FieldPath: annotationPath(key),
				Message:   "Ingress " + ing.Name + " on class " + class + " uses issuer " + issuer + "; that class uses " + allowed,
				Evidence:  map[string]string{"class": class, "issuer": issuer, "allowedIssuer": allowed},
			})
		}
	}
	return out
}

// kongPluginMissing flags an Ingress whose konghq.com/plugins annotation
// names a plugin that is not in the output: Kong then routes without it,
// so an IP restriction or auth plugin silently does nothing.
type kongPluginMissing struct{ meta }

func newKongPluginMissing() rules.Rule {
	return kongPluginMissing{meta{
		id:       "kong-plugin-missing",
		category: CategoryIngress,
		severity: rules.SeverityHigh,
		modes:    ingressModes,
		description: "An Ingress names a Kong plugin in its konghq.com/plugins annotation that is neither a KongPlugin " +
			"in the Ingress's namespace nor a KongClusterPlugin. Kong logs the error and serves the route without the " +
			"plugin, so a missing ip-restriction or auth plugin leaves the route open. A tenant overlay whose namePrefix " +
			"renamed the plugin, while the annotation still uses the old name, is the usual cause.",
	}}
}

func (r kongPluginMissing) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	lookup := kongPluginLookup(s)
	var out []rules.Finding
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		missing := map[string]bool{}
		for _, name := range pluginNames(ing) {
			if lookup(ing.Namespace, name) == nil {
				missing[name] = true
			}
		}
		if len(missing) == 0 {
			continue
		}
		names := slices.Sorted(maps.Keys(missing))
		out = append(out, rules.Finding{
			Resource:  ing.Ref(),
			FieldPath: annotationPath(annotationKongPlugins),
			Message:   "Ingress " + ing.Name + " uses Kong plugin " + strings.Join(names, ", ") + ", which is not in the output",
			Evidence:  map[string]string{"missing": strings.Join(names, ","), "annotation": ing.Annotations[annotationKongPlugins]},
		})
	}
	return out
}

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
