package collector

import (
	"errors"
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
