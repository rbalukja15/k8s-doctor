package collector_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
)

// emptyCluster answers every list with no items, as a cluster with nothing
// in it would, to the test token; anyone else gets a 401.
func emptyCluster(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			unauthorized(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList") {
			_, _ = w.Write([]byte(`{"kind":"PartialObjectMetadataList","apiVersion":"meta.k8s.io/v1","metadata":{},"items":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"List","apiVersion":"v1","metadata":{},"items":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func unauthorizedCluster(t *testing.T) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { unauthorized(w) }))
	t.Cleanup(srv.Close)
	return srv
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
}

func slowCluster(t *testing.T) *httptest.Server {
	done := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(done); srv.Close() })
	return srv
}

// writeKubeconfig writes a kubeconfig with one context per entry: a
// server URL, and an exec command when it is not empty. Servers are TLS:
// client-go sends no credentials over plain http. A failing exec
// plugin does not fail the request: client-go logs it and sends the
// request without credentials, which the API server then rejects.
func writeKubeconfig(t *testing.T, contexts map[string][2]string) string {
	var b strings.Builder
	b.WriteString("apiVersion: v1\nkind: Config\nclusters:\n")
	for name, c := range contexts {
		b.WriteString("- name: " + name + "\n  cluster: {server: \"" + c[0] + "\", insecure-skip-tls-verify: true}\n")
	}
	b.WriteString("users:\n")
	for name, c := range contexts {
		if c[1] != "" {
			b.WriteString("- name: " + name + "\n  user:\n    exec:\n      apiVersion: client.authentication.k8s.io/v1\n      command: " + c[1] + "\n      interactiveMode: Never\n")
		} else {
			b.WriteString("- name: " + name + "\n  user: {token: test}\n")
		}
	}
	b.WriteString("contexts:\n")
	for name := range contexts {
		b.WriteString("- name: " + name + "\n  context: {cluster: " + name + ", user: " + name + "}\n")
	}
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func collectContext(kubeconfig, name string, timeout time.Duration) error {
	opts := collector.ClusterOptions{Kubeconfig: kubeconfig, Context: name}
	clients, err := collector.NewClients(opts)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, err = collector.Cluster(ctx, clients, opts)
	return err
}

func TestContextFailures(t *testing.T) {
	kubeconfig := writeKubeconfig(t, map[string][2]string{
		"good":    {emptyCluster(t).URL},
		"expired": {unauthorizedCluster(t).URL},
		"exec":    {emptyCluster(t).URL, "k8s-doctor-test-no-such-plugin"},
		"slow":    {slowCluster(t).URL},
	})
	names, err := collector.KubeContexts(kubeconfig)
	if err != nil || strings.Join(names, ",") != "exec,expired,good,slow" {
		t.Fatalf("KubeContexts = %v, %v", names, err)
	}
	if err := collectContext(kubeconfig, "good", 10*time.Second); err != nil {
		t.Fatalf("good: %v", err)
	}
	authMsg := "context %s: credentials expired or invalid, re-authenticate (e.g. run your kubelogin/oidc-login command) and retry"
	for name, want := range map[string][2]string{
		"expired": {collector.FailureAuth, strings.Replace(authMsg, "%s", "expired", 1)},
		"exec":    {collector.FailureAuth, strings.Replace(authMsg, "%s", "exec", 1)},
		"slow":    {collector.FailureUnreachable, "context slow: API server unreachable: timed out (API server not answering, or a credential plugin waiting for a login; see --timeout)"},
	} {
		err := collectContext(kubeconfig, name, 500*time.Millisecond)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		class, msg := collector.DescribeError(name, err)
		// A plugin failure may surface as its own error (then its cause is
		// appended) or as the 401 the credential-less request gets.
		if class != want[0] || (msg != want[1] && !strings.HasPrefix(msg, want[1]+" (")) {
			t.Errorf("%s: %v\n got %s: %s\nwant %s: %s", name, err, class, msg, want[0], want[1])
		}
	}
}

func TestDescribeErrorUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens there now
	kubeconfig := writeKubeconfig(t, map[string][2]string{"gone": {url}})
	err := collectContext(kubeconfig, "gone", 5*time.Second)
	if err == nil {
		t.Fatal("no error")
	}
	class, msg := collector.DescribeError("gone", err)
	if class != collector.FailureUnreachable || !strings.HasPrefix(msg, "context gone: API server unreachable: ") || !strings.Contains(msg, "refused") {
		t.Errorf("got %s: %s", class, msg)
	}
}

func TestForbiddenIsNotAuth(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"namespaces is forbidden: User \"oidc:alice\" cannot list resource \"namespaces\"","reason":"Forbidden","code":403}`))
	}))
	t.Cleanup(srv.Close)
	kubeconfig := writeKubeconfig(t, map[string][2]string{"oidc-prod": {srv.URL}})
	err := collectContext(kubeconfig, "oidc-prod", 5*time.Second)
	if err == nil {
		t.Fatal("no error")
	}
	if class, msg := collector.DescribeError("oidc-prod", err); class != collector.FailureOther || !strings.Contains(msg, "forbidden") {
		t.Errorf("got %s: %s", class, msg)
	}
}

func TestDescribeAuthPluginCause(t *testing.T) {
	const prefix = "context dev: credentials expired or invalid, re-authenticate (e.g. run your kubelogin/oidc-login command) and retry"
	for text, want := range map[string]string{
		`Get "https://x": getting credentials: exec: executable kubelogin not found` + "\n\nIt looks like you are trying to use a client-go credential plugin": prefix + " (exec: executable kubelogin not found)",
		`getting credentials: exec: executable kubelogin failed with exit code 1`:                                                                              prefix + " (exec: executable kubelogin failed with exit code 1)",
		// Plugin output can hold a token: never quoted.
		`getting credentials: decoding stdout: {"status":{"token":"s3cr3t-tok"}} oidc-login`: prefix,
		`getting credentials: exec: fork/exec: token=s3cr3t-tok exec plugin`:                 prefix,
	} {
		class, msg := collector.DescribeError("dev", errors.New(text))
		if class != collector.FailureAuth || msg != want {
			t.Errorf("%q: got %s: %s", text, class, msg)
		}
		if strings.Contains(msg, "s3cr3t") {
			t.Errorf("token leaked: %s", msg)
		}
	}
}

func TestStatusErrorTextIsNotAuth(t *testing.T) {
	err := apierrors.NewInternalError(errors.New("webhook said: token expired for exec plugin"))
	if class := collector.ClassifyError(err); class != collector.FailureOther {
		t.Errorf("got %s", class)
	}
}
