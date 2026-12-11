package checks

import (
	"testing"
)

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
