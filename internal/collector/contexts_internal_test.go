package collector

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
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

func TestTruncate(t *testing.T) {
	long := strings.Repeat("a", maxCauseLen-1) + "é" + strings.Repeat("b", 400)
	got := truncate(long, maxCauseLen)
	if !utf8.ValidString(got) || len(got) > maxCauseLen+len("…") || !strings.HasSuffix(got, "…") {
		t.Errorf("truncate gave %d bytes, valid=%v: %q", len(got), utf8.ValidString(got), got[len(got)-10:])
	}
	if truncate("short", maxCauseLen) != "short" {
		t.Error("short text changed")
	}
}
