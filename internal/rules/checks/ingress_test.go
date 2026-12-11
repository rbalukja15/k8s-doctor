package checks

import (
	"slices"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

func ingress(ns, name string, annotations map[string]string, class string, tls bool) snapshot.Ingress {
	i := snapshot.Ingress{ObjectMeta: snapshot.ObjectMeta{Namespace: ns, Name: name}, Annotations: annotations, IngressClassName: class}
	if tls {
		i.TLS = []snapshot.IngressTLS{{Hosts: []string{name + ".example.com"}, SecretName: name + "-tls"}}
	}
	return i
}

func flagged(fs []rules.Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Resource.Name)
	}
	slices.Sort(out)
	return out
}

func TestIssuerMismatchBranches(t *testing.T) {
	r, err := newIssuerMismatch().(issuerMismatch).WithParams(&issuerParams{IssuerByClass: map[string]string{"kong-a": "issuer-a"}})
	if err != nil {
		t.Fatal(err)
	}
	s := &snapshot.Snapshot{Spec: snapshot.Spec{Ingresses: []snapshot.Ingress{
		ingress("shop", "legacy-class", map[string]string{annotationIngressClass: "kong-a", annotationClusterIssuer: "issuer-b"}, "", true),
		ingress("shop", "namespaced-issuer", map[string]string{annotationIssuer: "issuer-b"}, "kong-a", true),
		ingress("shop", "namespaced-ok", map[string]string{annotationIssuer: "issuer-a"}, "kong-a", true),
		ingress("shop", "no-tls-no-issuer", nil, "kong-a", false),
		ingress("shop", "tls-no-issuer", nil, "kong-a", true),
		ingress("shop", "unmapped", map[string]string{annotationClusterIssuer: "issuer-b"}, "nginx", true),
		ingress("shop", "class-beats-annotation", map[string]string{annotationIngressClass: "nginx", annotationClusterIssuer: "issuer-a"}, "kong-a", true),
	}}}
	want := []string{"legacy-class", "namespaced-issuer", "tls-no-issuer"}
	if got := flagged(r.Evaluate(s)); !slices.Equal(got, want) {
		t.Errorf("flagged %v, want %v", got, want)
	}
}

func TestKongPluginLookup(t *testing.T) {
	plugins := []snapshot.KongPlugin{
		{Kind: snapshot.KindKongPlugin, ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "allow"}, Plugin: "ip-restriction"},
		{Kind: snapshot.KindKongClusterPlugin, ObjectMeta: snapshot.ObjectMeta{Name: "allow"}, Plugin: "cors"},
		{Kind: snapshot.KindKongClusterPlugin, ObjectMeta: snapshot.ObjectMeta{Name: "global"}, Plugin: "ip-restriction"},
		{Kind: snapshot.KindKongPlugin, ObjectMeta: snapshot.ObjectMeta{Namespace: "other", Name: "elsewhere"}, Plugin: "ip-restriction"},
	}
	s := &snapshot.Snapshot{Spec: snapshot.Spec{KongPlugins: plugins, Ingresses: []snapshot.Ingress{
		ingress("shop", "namespaced", map[string]string{annotationKongPlugins: "allow"}, "kong-a", false),
		ingress("shop", "cluster", map[string]string{annotationKongPlugins: " global , global"}, "kong-a", false),
		ingress("shop", "other-namespace", map[string]string{annotationKongPlugins: "elsewhere"}, "kong-a", false),
		ingress("other", "same-namespace", map[string]string{annotationKongPlugins: "elsewhere"}, "kong-a", false),
		ingress("shop", "repeated-missing", map[string]string{annotationKongPlugins: "gone,gone"}, "kong-a", false),
	}}}
	lookup := kongPluginLookup(s)
	if k := lookup("shop", "allow"); k == nil || k.Plugin != "ip-restriction" {
		t.Errorf("namespaced plugin should win over the cluster plugin of the same name: %+v", k)
	}
	if k := lookup("other", "allow"); k == nil || k.Plugin != "cors" {
		t.Errorf("cluster plugin fallback: %+v", k)
	}
	fs := newKongPluginMissing().Evaluate(s)
	if got := flagged(fs); !slices.Equal(got, []string{"other-namespace", "repeated-missing"}) {
		t.Errorf("flagged %v", got)
	}
	for _, f := range fs {
		if f.Resource.Name == "repeated-missing" && f.Evidence["missing"] != "gone" {
			t.Errorf("a repeated name is listed once: %q", f.Evidence["missing"])
		}
	}
}

func TestTLSCovers(t *testing.T) {
	for _, c := range []struct {
		tls, host string
		want      bool
	}{
		{"shop.example.com", "shop.example.com", true},
		{"Shop.example.com", "shop.example.com", true},
		{"*.example.com", "shop.example.com", true},
		{"*.example.com", "a.b.example.com", false},
		{"*.example.com", "example.com", false},
		{"*.example.com", ".example.com", false},
		{"shop.example.com", "www.shop.example.com", false},
	} {
		if got := tlsCovers(c.tls, c.host); got != c.want {
			t.Errorf("tlsCovers(%q, %q) = %v, want %v", c.tls, c.host, got, c.want)
		}
	}
}

func TestIngressParamErrors(t *testing.T) {
	if _, err := newInternalHostUnrestricted().(internalHostUnrestricted).WithParams(&internalHostParams{InternalHosts: []string{"[bad"}}); err == nil {
		t.Error("bad pattern accepted")
	}
	if _, err := newInternalHostUnrestricted().(internalHostUnrestricted).WithParams(&internalHostParams{}); err == nil {
		t.Error("empty internalHosts accepted")
	}
	if _, err := newTLSSecretShared().(tlsSecretShared).WithParams(&tlsSecretParams{MaxHosts: -1}); err == nil {
		t.Error("maxHosts -1 accepted")
	}
	if r, err := newTLSSecretShared().(tlsSecretShared).WithParams(&tlsSecretParams{}); err != nil || r.(tlsSecretShared).maxHosts != 1 {
		t.Errorf("params {}: %v, %+v", err, r)
	}
	r, err := newTLSSecretShared().(tlsSecretShared).WithParams(nil)
	if err != nil || r.(tlsSecretShared).maxHosts != 1 {
		t.Errorf("no params: %v, %+v", err, r)
	}
}

func TestSecretRefParams(t *testing.T) {
	if _, err := newSecretRefMissing().(secretRefMissing).WithParams(&secretRefParams{RuntimeSecrets: []string{"[bad"}}); err == nil {
		t.Error("bad pattern accepted")
	}
	r, err := newSecretRefMissing().(secretRefMissing).WithParams(&secretRefParams{RuntimeSecrets: []string{"*-tls"}})
	if err != nil || !r.(secretRefMissing).atRuntime("web-tls") || r.(secretRefMissing).atRuntime("web-db") {
		t.Errorf("runtimeSecrets: %v", err)
	}
}
