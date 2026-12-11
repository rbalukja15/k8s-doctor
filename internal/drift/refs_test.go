package drift_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// TestDiffSecretReferences: two tenants whose env secretKeyRef,
// imagePullSecrets and projected volume name their own prefixed Secrets,
// one of them provided by a SealedSecret, compare equal.
func TestDiffSecretReferences(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"base/kustomization.yaml": "resources: [app.yaml]\n",
		"base/app.yaml": `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      imagePullSecrets: [{name: pull}]
      containers:
        - name: web
          image: registry.example.com/web:1.0
          env:
            - name: DB_PASSWORD
              valueFrom: {secretKeyRef: {name: creds, key: password}}
      volumes:
        - name: bundle
          projected:
            sources: [{secret: {name: bundle}}]
---
apiVersion: v1
kind: Secret
metadata: {name: pull}
type: kubernetes.io/dockerconfigjson
data: {.dockerconfigjson: e30=}
---
apiVersion: v1
kind: Secret
metadata: {name: bundle}
data: {ca.crt: e30=}
---
apiVersion: bitnami.com/v1alpha1
kind: SealedSecret
metadata: {name: creds}
spec:
  encryptedData: {password: AgBfake}
`,
	}
	for _, tenant := range []string{"acme", "globex"} {
		// kustomize renames references to Secrets it renames, but not to
		// the Secret a SealedSecret creates, so the overlay patches that
		// one by hand, as tenant overlays do.
		files[tenant+"/kustomization.yaml"] = "namespace: " + tenant + "\nnamePrefix: " + tenant + "-\nresources: [../base]\n" +
			"patches:\n  - target: {kind: Deployment, name: web}\n    patch: |-\n" +
			"      - op: replace\n        path: /spec/template/spec/containers/0/env/0/valueFrom/secretKeyRef/name\n        value: " + tenant + "-creds\n"
	}
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	acme, err := collector.Manifests(filepath.Join(root, "acme"))
	if err != nil {
		t.Fatal(err)
	}
	globex, err := collector.Manifests(filepath.Join(root, "globex"))
	if err != nil {
		t.Fatal(err)
	}
	w := acme.Spec.Workloads[0].Template.Spec
	if w.ImagePullSecrets[0] != "acme-pull" || w.Containers[0].Env[0].Ref != "acme-creds" || w.Volumes[0].ProjectedSecrets[0].Name != "acme-bundle" {
		t.Fatalf("the fixture does not rename what it should: %+v", w)
	}
	if f := diff(t, acme, globex, defaults(t)); len(f) != 0 {
		t.Errorf("acme vs globex:\n%s", describe(f))
	}
}
