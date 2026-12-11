package collector

import (
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"testing"
)

func TestClassifyErrorText(t *testing.T) {
	for text, want := range map[string]string{
		`getting credentials: exec: executable kubelogin failed with exit code 1`: FailureAuth,
		`failed to refresh token: oauth2: "invalid_grant" "Token is not active"`:  FailureAuth,
		`the server has asked for the client to provide credentials`:              FailureOther,
		`namespaces is forbidden: User "oidc:alice" cannot list resource`:         FailureOther,
		`context "prod-oidc" does not exist`:                                      FailureOther,
	} {
		if got := ClassifyError(errors.New(text)); got != want {
			t.Errorf("ClassifyError(%q) = %s, want %s", text, got, want)
		}
	}
}

func TestClassifyNetworkErrors(t *testing.T) {
	get := func(err error) error { return &url.Error{Op: "Get", URL: "https://x", Err: err} }
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"refused":     {get(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}), FailureUnreachable},
		"dns":         {get(&net.DNSError{Err: "no such host", Name: "x"}), FailureUnreachable},
		"certificate": {get(x509.UnknownAuthorityError{}), FailureOther},
	} {
		if got := ClassifyError(c.err); got != c.want {
			t.Errorf("%s: ClassifyError = %s, want %s", name, got, c.want)
		}
	}
}
