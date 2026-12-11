package collector

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCredentialKey(t *testing.T) {
	for key, want := range map[string]bool{
		"password": true, "apiKey": true, "api_key": true, "token": true, "tokens": true,
		"clientSecret": true, "Authorization": true, "privateKey": true, "credentials": true,
		"secretKey": true, // ends in "key", not "name"
		"accessKey": true, "db_passwd": true, "bearer": true,
		"passphrase": true, "sshKey": true, "psk": true, "dsn": true, "connectionString": true,
		"signingKey": true, "auth": true, "basicAuth": true, "oauthIssuerURL": false, "passthrough": false,
		"secretName": false, "tokenName": false, "tokenSecretName": false,
		"replicas": false, "image": false, "keys": false,
	} {
		if got := credentialKey(key); got != want {
			t.Errorf("credentialKey(%q) = %v, want %v", key, got, want)
		}
	}
}

func TestSanitizeSpec(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"string credential", `{"password":"x"}`, `{"password":"[REDACTED]"}`},
		{"list credential", `{"tokens":["x"]}`, `{"tokens":"[REDACTED]"}`},
		{"map credential", `{"password":{"value":"x"}}`, `{"password":"[REDACTED]"}`},
		{"name kept", `{"secretName":"tls"}`, `{"secretName":"tls"}`},
		{"null kept", `{"password":null}`, `{"password":null}`},
		{"env list", `{"env":[{"name":"A","value":"x"}]}`, `{"env":[{"name":"A"}]}`},
		{"header match kept", `{"matches":[{"headers":[{"name":"x-tenant","value":"acme"}]}]}`, `{"matches":[{"headers":[{"name":"x-tenant","value":"acme"}]}]}`},
		{"envoy map kept", `{"envoy":{"logLevel":"info"}}`, `{"envoy":{"logLevel":"info"}}`},
		{"name key with a map", `{"passwordName":{"value":"x"}}`, `{"passwordName":"[REDACTED]"}`},
		{"auth map", `{"auth":{"user":"u","pass":"p"}}`, `{"auth":"[REDACTED]"}`},
		{"other env list", `{"extraEnv":[{"name":"A","value":"x"}]}`, `{"extraEnv":[{"name":"A"}]}`},
		{"env map", `{"envVars":{"A":"x"}}`, `{"envVars":{"A":"[REDACTED]"}}`},
		{"helm parameters", `{"helm":{"parameters":[{"name":"a","value":"x"}]}}`, `{"helm":{"parameters":[{"name":"a"}]}}`},
		{"helm values", `{"helm":{"values":"a: x","valuesObject":{"a":"x"}}}`, `{"helm":{"values":"[REDACTED]","valuesObject":"[REDACTED]"}}`},
		{"url userinfo", `{"repoURL":"https://u:p@git.example.com/r.git"}`, `{"repoURL":"https://[REDACTED]@git.example.com/r.git"}`},
		{"url query", `{"url":"https://h.example.com/?token=x&mode=ok"}`, `{"url":"https://h.example.com/?token=[REDACTED]\u0026mode=ok"}`},
		{"numbers kept", `{"port":8080}`, `{"port":8080}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := sanitizeSpec(json.RawMessage(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestAnnotationsRedacted(t *testing.T) {
	got := annotations(map[string]string{
		lastApplied:                 "{}",
		"example.com/auth-token":    "x",
		"secrets.example.com/owner": "team-a",
		"example.com/callback":      "https://u:p@h.example.com/",
	})
	want := map[string]string{
		"example.com/auth-token":    redacted,
		"secrets.example.com/owner": "team-a",
		"example.com/callback":      "https://[REDACTED]@h.example.com/",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestOversizedSpecDropped(t *testing.T) {
	g := genericObject{Kind: "Widget", Spec: json.RawMessage(`{"blob":"` + strings.Repeat("a", maxObjectSpec) + `"}`)}
	g.Name = "big"
	o := g.normalize("example.com")
	if o.Spec != nil || !strings.Contains(o.Note, "64 KiB") {
		t.Errorf("spec kept (%d bytes), note %q", len(o.Spec), o.Note)
	}
}
