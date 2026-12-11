package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rbalukja15/k8s-doctor/internal/cli"
	"github.com/rbalukja15/k8s-doctor/internal/report"
)

// contextsKubeconfig writes a kubeconfig whose "prod" context reaches an
// empty cluster and whose "staging" context's token is rejected.
func contextsKubeconfig(t *testing.T) string {
	t.Helper()
	ok := emptyClusterServer(t)
	expired := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
	}))
	t.Cleanup(expired.Close)
	cfg := `apiVersion: v1
kind: Config
current-context: prod
clusters:
- {name: prod, cluster: {server: "` + ok.URL + `", insecure-skip-tls-verify: true}}
- {name: staging, cluster: {server: "` + expired.URL + `", insecure-skip-tls-verify: true}}
users:
- {name: u, user: {token: test}}
contexts:
- {name: prod, context: {cluster: prod, user: u}}
- {name: staging, context: {cluster: staging, user: u}}
`
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// emptyClusterServer serves an API server with no objects.
func emptyClusterServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

// TestCheckContextsParallel runs more healthy contexts than are collected
// at once; run it with -race to check the shared engine and results.
func TestCheckContextsParallel(t *testing.T) {
	names := []string{"c6", "c2", "c5", "c1", "c4", "c3"}
	var b strings.Builder
	b.WriteString("apiVersion: v1\nkind: Config\nusers:\n- {name: u, user: {token: test}}\nclusters:\n")
	for _, n := range names {
		b.WriteString("- {name: " + n + `, cluster: {server: "` + emptyClusterServer(t).URL + `", insecure-skip-tls-verify: true}}` + "\n")
	}
	b.WriteString("contexts:\n")
	for _, n := range names {
		b.WriteString("- {name: " + n + ", context: {cluster: " + n + ", user: u}}\n")
	}
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run("check", "--cluster", "--kubeconfig", kubeconfig, "--all-contexts", "--format", "json")
	if code != cli.ExitOK {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	var rep report.MultiReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tr := range rep.Targets {
		if tr.Status != report.TargetOK {
			t.Errorf("%s: %+v", tr.Path, tr)
		}
		got = append(got, tr.Path)
	}
	if strings.Join(got, ",") != "c1,c2,c3,c4,c5,c6" {
		t.Errorf("targets %v", got)
	}
}

func TestCheckContexts(t *testing.T) {
	kubeconfig := contextsKubeconfig(t)
	const authMsg = "context staging: credentials expired or invalid, re-authenticate (e.g. run your kubelogin/oidc-login command) and retry"
	for _, args := range [][]string{
		{"--context", "staging,prod"},
		{"--context", "prod", "--context", "staging"},
		{"--all-contexts"},
	} {
		code, out, errOut := run(append([]string{"check", "--cluster", "--kubeconfig", kubeconfig, "--format", "json"}, args...)...)
		if code != cli.ExitError {
			t.Errorf("%v: code %d, stderr %s", args, code, errOut)
		}
		if !strings.Contains(errOut, "check: "+authMsg+"\n") || !strings.Contains(errOut, "1 of 2 contexts not collected") {
			t.Errorf("%v: stderr %q", args, errOut)
		}
		validateV2(t, []byte(out))
		var rep report.MultiReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatal(err)
		}
		if len(rep.Targets) != 2 || strings.Join(rep.Input.Contexts, ",") != "prod,staging" {
			t.Fatalf("%v: targets %+v, contexts %v", args, rep.Targets, rep.Input.Contexts)
		}
		prod, staging := rep.Targets[0], rep.Targets[1]
		if prod.Path != "prod" || prod.Status != report.TargetOK || prod.Source != "context" {
			t.Errorf("%v: prod %+v", args, prod)
		}
		if staging.Path != "staging" || staging.Status != report.TargetAuthFailed || staging.Error != authMsg {
			t.Errorf("%v: staging %+v", args, staging)
		}
		if rep.Summary.ByStatus[report.TargetAuthFailed] != 1 || rep.Summary.ByStatus[report.TargetOK] != 1 {
			t.Errorf("%v: byStatus %v", args, rep.Summary.ByStatus)
		}
	}

	code, out, _ := run("check", "--cluster", "--kubeconfig", kubeconfig, "--context", "prod,staging", "--color", "never")
	if code != cli.ExitError || !strings.Contains(out, "auth-failed   staging  "+authMsg) || !strings.Contains(out, "1 not collected") {
		t.Errorf("text: code %d\n%s", code, out)
	}
}

func TestCheckSingleContextAuth(t *testing.T) {
	kubeconfig := contextsKubeconfig(t)
	code, _, errOut := run("check", "--cluster", "--kubeconfig", kubeconfig, "--context", "staging")
	want := "check: context staging: credentials expired or invalid, re-authenticate (e.g. run your kubelogin/oidc-login command) and retry\n"
	if code != cli.ExitError || errOut != want {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
	if code, _, errOut := run("check", "--cluster", "--kubeconfig", kubeconfig); code != cli.ExitOK {
		t.Errorf("current context: code %d, stderr %q", code, errOut)
	}
}

func TestCheckContextsFlagErrors(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"check", "--cluster", "--context", "a", "--all-contexts"}, "cannot be combined"},
		{[]string{"check", "--cluster", "--context", "a,b", "--format", "html"}, "html is single-input"},
		{[]string{"check", "--cluster", "--all-contexts", "--llm"}, "--llm is not supported"},
		{[]string{"check", "--manifests", "testdata", "--all-contexts"}, "only apply to --cluster"},
		{[]string{"snapshot", "--cluster", "--context", "a,b"}, "one --context at most"},
		{[]string{"check", "--cluster", "--context", "a,b", "--patches"}, "not supported with several contexts"},
	} {
		code, _, errOut := run(c.args...)
		if code != cli.ExitUsage || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: code %d, stderr %q", c.args, code, errOut)
		}
	}
}

func TestCheckContextsDuplicates(t *testing.T) {
	kubeconfig := contextsKubeconfig(t)
	code, out, errOut := run("check", "--cluster", "--kubeconfig", kubeconfig, "--context", "prod,prod", "--format", "json")
	if code != cli.ExitOK {
		t.Fatalf("code %d, stderr %s", code, errOut)
	}
	// One distinct context is a plain single-context run: a v1 report.
	var rep struct {
		SchemaVersion string `json:"schemaVersion"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil || rep.SchemaVersion != report.SchemaVersion {
		t.Errorf("report %+v, %v\n%s", rep, err, out[:min(len(out), 300)])
	}
	code, _, errOut = run("check", "--cluster", "--kubeconfig", kubeconfig, "--context", "staging,staging", "--format", "json")
	if code != cli.ExitError || !strings.Contains(errOut, "context staging: credentials expired") {
		t.Errorf("staging,staging: code %d, stderr %q", code, errOut)
	}
}

// TestCheckContextsHangingPlugin checks that --timeout stops a credential
// plugin that never returns (one waiting for a browser login, say).
func TestCheckContextsHangingPlugin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell plugin")
	}
	dir := t.TempDir()
	plugin := filepath.Join(dir, "hang")
	if err := os.WriteFile(plugin, []byte("#!/bin/sh\nexec sleep 4\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	srv := emptyClusterServer(t)
	cfg := `apiVersion: v1
kind: Config
clusters:
- {name: c, cluster: {server: "` + srv.URL + `", insecure-skip-tls-verify: true}}
users:
- {name: tok, user: {token: test}}
- name: hang
  user:
    exec: {apiVersion: client.authentication.k8s.io/v1, command: "` + plugin + `", interactiveMode: Never}
contexts:
- {name: a, context: {cluster: c, user: tok}}
- {name: b, context: {cluster: c, user: hang}}
`
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	code, _, errOut := run("check", "--cluster", "--kubeconfig", kubeconfig, "--all-contexts", "--timeout", "1s", "--format", "json")
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("run took %s", took)
	}
	if code != cli.ExitError || !strings.Contains(errOut, "context b: API server unreachable: timed out") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
}
