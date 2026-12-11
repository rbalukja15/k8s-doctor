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
	s, err := collector.ManifestsWith(dir, collector.ManifestOptions{InspectKeys: []string{"*.yaml"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Inspected) != 1 {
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
