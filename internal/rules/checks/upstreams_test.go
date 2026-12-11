package checks

import "testing"

func TestInCluster(t *testing.T) {
	ns := map[string]bool{"shop": true, "auth": true}
	for host, want := range map[string]string{
		"catalog":                         "shop/catalog",
		"keycloak.auth":                   "auth/keycloak",
		"keycloak.auth.svc":               "auth/keycloak",
		"keycloak.auth.svc.cluster.local": "auth/keycloak",
		"keycloak.unknown":                "",
		"example.com":                     "",
		"api.example.com":                 "",
		"10.0.0.1":                        "",
		"keycloak.elsewhere.svc":          "elsewhere/keycloak",
		"a.b.svc.example.com":             "",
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
