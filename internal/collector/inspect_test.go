package collector_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

const acmeTenant = "../../fixtures/e2e/gitops/deployables/webshop/overlays/prod/tenant/acme"

// TestInspectedGitops is the #44 acceptance check on the #37 fixture: a URL
// placeholder filled from a ConfigMap key resolves, one filled from a
// SealedSecret is unresolved: secret, and the userinfo is scrubbed.
func TestInspectedGitops(t *testing.T) {
	s, err := collector.ManifestsWith(acmeTenant, collector.ManifestOptions{InspectKeys: []string{"*_URL"}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]snapshot.InspectedValue{}
	for _, v := range s.Inspected {
		if v.Namespace != "webshop-acme" || !strings.HasPrefix(v.ConfigMap, "acme-webshop-config-") {
			t.Errorf("unexpected source %s/%s", v.Namespace, v.ConfigMap)
		}
		got[v.Key] = v
	}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, []string{"CATALOG_SERVICE_URL", "DATABASE_URL", "ORDERS_SERVICE_URL"}) {
		t.Fatalf("inspected keys %v", keys)
	}
	orders := got["ORDERS_SERVICE_URL"]
	if len(orders.Placeholders) != 1 || orders.Placeholders[0].Value != "http://catalog:8080" || orders.Placeholders[0].Unresolved != "" ||
		!strings.HasSuffix(orders.Placeholders[0].From, ":CATALOG_SERVICE_URL") {
		t.Errorf("ORDERS_SERVICE_URL placeholders %+v", orders.Placeholders)
	}
	db := got["DATABASE_URL"]
	if len(db.Placeholders) != 1 || db.Placeholders[0].Unresolved != snapshot.UnresolvedSecret || db.Placeholders[0].Value != "" ||
		db.Placeholders[0].From != "Secret/webshop-acme/acme-webshop-db:DB_PASSWORD" {
		t.Errorf("DATABASE_URL placeholders %+v", db.Placeholders)
	}
	if db.Value != "postgres://[REDACTED]@db:5432/shop" {
		t.Errorf("DATABASE_URL value %q", db.Value)
	}
	if strings.Contains(string(marshal(t, s)), "info") {
		t.Error("the value of LOG_LEVEL, which matches no pattern, reached the snapshot")
	}
}

// TestNoInspectNoValues: without inspect keys no ConfigMap value is kept.
func TestNoInspectNoValues(t *testing.T) {
	s := collect(t, acmeTenant)
	if s.Inspected != nil {
		t.Errorf("inspected %+v", s.Inspected)
	}
	out := string(marshal(t, s))
	for _, v := range []string{"http://catalog:8080", "${CATALOG_SERVICE_URL}", "postgres://"} {
		if strings.Contains(out, v) {
			t.Errorf("snapshot contains %q", v)
		}
	}
}

// TestPlaceholderSources covers the other ways a variable can be set: an
// env configMapKeyRef, an env secretKeyRef, a literal (whose value is never
// read), a missing variable, and a ConfigMap that no workload uses.
func TestPlaceholderSources(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"all.yaml": `apiVersion: v1
kind: ConfigMap
metadata: {name: gateway, namespace: gw}
data:
  routes.yaml: "a=${FROM_CM} b=${FROM_SECRET} c=${LITERAL} d=${MISSING} e=${FROM_CM}"
---
apiVersion: v1
kind: ConfigMap
metadata: {name: hosts, namespace: gw}
data:
  auth: https://auth.example.com
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: gateway, namespace: gw}
spec:
  selector: {matchLabels: {app: gw}}
  template:
    metadata: {labels: {app: gw}}
    spec:
      containers:
        - name: gw
          image: registry.example.com/gw:1.0
          env:
            - name: FROM_CM
              valueFrom: {configMapKeyRef: {name: hosts, key: auth}}
            - name: FROM_SECRET
              valueFrom: {secretKeyRef: {name: gw-creds, key: token}}
            - {name: LITERAL, value: literal-value-never-read}
          volumeMounts: [{name: routes, mountPath: /routes}]
      volumes:
        - name: routes
          configMap: {name: gateway}
`})
	s, err := collector.ManifestsWith(dir, collector.ManifestOptions{InspectKeys: []string{"*.yaml", "auth"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Inspected) != 2 || s.Inspected[0].Key != "routes.yaml" {
		t.Fatalf("inspected %+v", s.Inspected)
	}
	want := []snapshot.Placeholder{
		{Name: "FROM_CM", Value: "https://auth.example.com", From: "ConfigMap/gw/hosts:auth"},
		{Name: "FROM_SECRET", Unresolved: "secret", From: "Secret/gw/gw-creds:token"},
		{Name: "LITERAL", Unresolved: "unknown", From: "literal"},
		{Name: "MISSING", Unresolved: "unknown"},
	}
	if got := s.Inspected[0].Placeholders; !slices.Equal(got, want) {
		t.Errorf("placeholders\n got %+v\nwant %+v", got, want)
	}
	if strings.Contains(string(marshal(t, s)), "literal-value-never-read") {
		t.Error("a literal env value reached the snapshot")
	}
}

// TestPlaceholderNotInspected: a placeholder filled from a key the user did
// not name is not copied out; the source is still named.
func TestPlaceholderNotInspected(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"all.yaml": `apiVersion: v1
kind: ConfigMap
metadata: {name: gateway, namespace: gw}
data:
  AUTH_URL: "https://auth.example.com/?h=${API_HEADER}"
  API_HEADER: header-value-not-inspected
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: gateway, namespace: gw}
spec:
  selector: {matchLabels: {app: gw}}
  template:
    metadata: {labels: {app: gw}}
    spec:
      containers:
        - name: gw
          image: registry.example.com/gw:1.0
          envFrom: [{configMapRef: {name: gateway}}]
`})
	s, err := collector.ManifestsWith(dir, collector.ManifestOptions{InspectKeys: []string{"*_URL"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []snapshot.Placeholder{{Name: "API_HEADER", Unresolved: "not-inspected", From: "ConfigMap/gw/gateway:API_HEADER"}}
	if len(s.Inspected) != 1 || !slices.Equal(s.Inspected[0].Placeholders, want) {
		t.Errorf("inspected %+v", s.Inspected)
	}
	if strings.Contains(string(marshal(t, s)), "header-value-not-inspected") {
		t.Error("a value of a key that is not inspected reached the snapshot")
	}
}

// TestPlaceholderPrefixAndAmbiguity: envFrom's prefix is honored, and two
// containers that set the variable differently make it unknown instead of
// a guess.
func TestPlaceholderPrefixAndAmbiguity(t *testing.T) {
	dir := t.TempDir()
	deploy := func(name, env string) string {
		return `---
apiVersion: apps/v1
kind: Deployment
metadata: {name: ` + name + `, namespace: gw}
spec:
  selector: {matchLabels: {app: ` + name + `}}
  template:
    metadata: {labels: {app: ` + name + `}}
    spec:
      containers:
        - name: c
          image: registry.example.com/gw:1.0
          volumeMounts: [{name: cfg, mountPath: /cfg}]
` + env + `
      volumes: [{name: cfg, configMap: {name: gateway}}]
`
	}
	writeFiles(t, dir, map[string]string{"all.yaml": `apiVersion: v1
kind: ConfigMap
metadata: {name: gateway, namespace: gw}
data:
  routes.yaml: "${APP_HOST_URL} ${HOST_URL} ${SPLIT_URL}"
---
apiVersion: v1
kind: ConfigMap
metadata: {name: hosts, namespace: gw}
data:
  HOST_URL: http://catalog:8080
  OTHER_URL: http://other:8080
` + deploy("a", `          envFrom: [{prefix: APP_, configMapRef: {name: hosts}}]
          env:
            - name: SPLIT_URL
              valueFrom: {configMapKeyRef: {name: hosts, key: HOST_URL}}`) +
		deploy("b", `          env:
            - name: SPLIT_URL
              valueFrom: {configMapKeyRef: {name: hosts, key: OTHER_URL}}`)})
	s, err := collector.ManifestsWith(dir, collector.ManifestOptions{InspectKeys: []string{"*.yaml", "*_URL"}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(s.Inspected, func(v snapshot.InspectedValue) bool { return v.Key == "routes.yaml" })
	if i < 0 {
		t.Fatalf("inspected %+v", s.Inspected)
	}
	want := []snapshot.Placeholder{
		{Name: "APP_HOST_URL", Value: "http://catalog:8080", From: "ConfigMap/gw/hosts:HOST_URL"},
		{Name: "HOST_URL", Unresolved: "unknown"},
		{Name: "SPLIT_URL", Unresolved: "unknown", From: "ambiguous: containers set it differently"},
	}
	if got := s.Inspected[i].Placeholders; !slices.Equal(got, want) {
		t.Errorf("placeholders\n got %+v\nwant %+v", got, want)
	}
}
