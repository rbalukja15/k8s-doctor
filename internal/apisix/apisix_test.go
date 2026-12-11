package apisix_test

import (
	"slices"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/apisix"
)

func TestParse(t *testing.T) {
	c, err := apisix.Parse(`routes:
  - id: r1
    uri: /a
    uris: [/b]
    methods: [POST]
    plugins: {authz-keycloak: {permissions: ["a#GET"]}}
    upstream:
      scheme: https
      nodes: [{host: "${AUTH_HOST}", port: 443, weight: 1}]
  - name: r2
    uri: /c
    upstream_id: u1
upstreams:
  - id: u1
    nodes: {"svc.ns:8080": 1, "other.ns": 1}
#END
`)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Routes) != 2 || c.Routes[0].Key() != "r1" || c.Routes[1].Key() != "r2" {
		t.Fatalf("routes %+v", c.Routes)
	}
	if got := c.Routes[0].Paths(); !slices.Equal(got, []string{"/a", "/b"}) {
		t.Errorf("paths %v", got)
	}
	if got := c.Routes[0].Upstream.Hosts(); !slices.Equal(got, []string{"${AUTH_HOST}:443"}) {
		t.Errorf("inline upstream hosts %v", got)
	}
	if got := c.Upstreams[0].Hosts(); !slices.Equal(got, []string{"other.ns", "svc.ns:8080"}) {
		t.Errorf("map upstream hosts %v", got)
	}
	if _, err := apisix.Parse("routes: [\n"); err == nil {
		t.Error("broken YAML parsed")
	}
}

func TestPluginConfig(t *testing.T) {
	c, err := apisix.Parse(`routes:
  - {id: r, uri: /r, plugin_config_id: pc, plugins: {cors: {origins: "a"}}}
plugin_configs:
  - {id: pc, plugins: {cors: {origins: "b"}, authz-keycloak: {permissions: ["x#GET"]}}}
`)
	if err != nil {
		t.Fatal(err)
	}
	p := c.Plugins(&c.Routes[0])
	if len(p) != 2 || string(p["cors"]) != `{"origins":"a"}` {
		t.Errorf("plugins %v", p)
	}
}
