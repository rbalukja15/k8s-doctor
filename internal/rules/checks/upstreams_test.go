package checks

import (
	"errors"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

func TestInCluster(t *testing.T) {
	ns := map[string]bool{"shop": true, "auth": true}
	for host, want := range map[string]string{
		"catalog":                          "shop/catalog",
		"keycloak.auth":                    "auth/keycloak",
		"keycloak.auth.svc":                "auth/keycloak",
		"keycloak.auth.svc.cluster.local":  "auth/keycloak",
		"keycloak.unknown":                 "",
		"example.com":                      "",
		"api.example.com":                  "",
		"10.0.0.1":                         "",
		"keycloak.elsewhere.svc":           "elsewhere/keycloak",
		"a.b.svc.example.com":              "",
		"localhost":                        "",
		"keycloak.auth.svc.cluster.local.": "auth/keycloak",
		"::1":                              "",
	} {
		svc, n, ok := inCluster(host, "shop", ns)
		got := ""
		if ok {
			got = n + "/" + svc
		}
		if got != want {
			t.Errorf("inCluster(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestHostOnly(t *testing.T) {
	for in, want := range map[string]string{
		"Catalog:80":   "catalog",
		"catalog":      "catalog",
		"[::1]:8080":   "::1",
		"[::1]":        "::1",
		"10.0.0.1:443": "10.0.0.1",
	} {
		if got := hostOnly(in); got != want {
			t.Errorf("hostOnly(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFill(t *testing.T) {
	v := &snapshot.InspectedValue{Placeholders: []snapshot.Placeholder{
		{Name: "HOST", Value: "catalog.shop"},
		{Name: "PASS", Unresolved: snapshot.UnresolvedSecret},
		{Name: "OTHER", Unresolved: snapshot.UnresolvedUnknown},
	}}
	for _, c := range []struct{ in, want, why string }{
		{"http://${HOST}/a", "http://catalog.shop/a", ""},
		{"http://u:${PASS}@${HOST}", "http://u:${PASS}@catalog.shop", snapshot.UnresolvedSecret},
		{"http://${OTHER}", "http://${OTHER}", snapshot.UnresolvedUnknown},
		{"http://${UNLISTED}", "http://${UNLISTED}", snapshot.UnresolvedUnknown},
		{"http://plain", "http://plain", ""},
	} {
		got, why := fill(v, c.in)
		if got != c.want || why != c.why {
			t.Errorf("fill(%q) = %q, %q; want %q, %q", c.in, got, why, c.want, c.why)
		}
	}
}

func TestInternalHTTPSParams(t *testing.T) {
	rule := newGatewayInternalHTTPS().(gatewayInternalHTTPS)
	if _, err := rule.WithParams(nil); !errors.Is(err, rules.ErrParamsRequired) {
		t.Errorf("nil params: got %v", err)
	}
	for _, p := range []*internalHTTPSParams{
		{},
		{InClusterHosts: []inClusterHost{{Host: "auth.example.com", Service: "keycloak"}}},
		{InClusterHosts: []inClusterHost{{Service: "keycloak.auth"}}},
	} {
		if _, err := rule.WithParams(p); err == nil {
			t.Errorf("params %+v accepted", p)
		}
	}
	r, err := rule.WithParams(&internalHTTPSParams{InClusterHosts: []inClusterHost{{Host: "Auth.Example.com", Service: "keycloak.auth"}}})
	if err != nil {
		t.Fatal(err)
	}
	if g := r.(gatewayInternalHTTPS); g.hosts[0].Host != "auth.example.com" || g.src.URLKeys[0] != "*_URL" {
		t.Errorf("not normalized: %+v", g)
	}
}

func TestUpstreamParamPatterns(t *testing.T) {
	if _, err := newUpstreamServiceMissing().(upstreamServiceMissing).WithParams(&upstreamSources{URLKeys: []string{"[*_URL"}}); err == nil {
		t.Error("bad urlKeys pattern accepted")
	}
	if _, err := newUpstreamUnverified().(upstreamUnverified).WithParams(&upstreamSources{APISIXKeys: []string{"["}}); err == nil {
		t.Error("bad apisixKeys pattern accepted")
	}
	if _, err := newGatewayInternalHTTPS().(gatewayInternalHTTPS).WithParams(&internalHTTPSParams{
		InClusterHosts: []inClusterHost{{Host: "a.example.com", Service: "a.b"}}, URLKeys: []string{"["},
	}); err == nil {
		t.Error("bad pattern accepted by gateway-internal-https")
	}
}

func TestHTTPOrUnknownScheme(t *testing.T) {
	for v, want := range map[string]bool{
		"http://catalog:8080":                   true,
		"HTTPS://auth.example.com":              true,
		"${CATALOG_URL}":                        true,
		"${SCHEME}://catalog":                   true,
		"redis://:${REDIS_PASSWORD}@redis:6379": false,
		"postgres://app:${DB_PASS}@db/shop":     false,
		"catalgo":                               true,
	} {
		if got := httpOrUnknownScheme(v); got != want {
			t.Errorf("httpOrUnknownScheme(%q) = %v, want %v", v, got, want)
		}
	}
}
