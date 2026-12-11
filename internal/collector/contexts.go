package collector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/clientcmd"
)

// Why a cluster could not be collected.
const (
	// FailureAuth: the credentials were rejected or could not be obtained
	// (a 401, an expired token, a failing exec plugin, an OIDC refresh).
	FailureAuth = "auth"
	// FailureUnreachable: the API server did not answer in time or could
	// not be reached at all.
	FailureUnreachable = "unreachable"
	// FailureOther is anything else, such as a missing permission.
	FailureOther = "other"
)

// authMarkers are error texts of credential failures that reach the
// collector without an API status: an exec plugin (kubelogin, cloud CLIs)
// or an OIDC auth provider fails before any request is sent.
var authMarkers = []string{
	"getting credentials",
	"exec plugin",
	"refresh token",
	"refresh_token",
	"invalid_grant",
	"oidc-login",
	"token is expired",
	"token has expired",
	"token expired",
}

// ClassifyError says why collecting from a cluster failed.
func ClassifyError(err error) string {
	// A 403 is a missing grant, not expired credentials, even when the
	// user name it quotes looks like oidc:alice.
	if apierrors.IsForbidden(err) {
		return FailureOther
	}
	if apierrors.IsUnauthorized(err) {
		return FailureAuth
	}
	// Other API status errors come from a server that accepted the
	// credentials; text they quote says nothing about them.
	var status apierrors.APIStatus
	text := strings.ToLower(err.Error())
	if !errors.As(err, &status) && slices.ContainsFunc(authMarkers, func(m string) bool { return strings.Contains(text, m) }) {
		return FailureAuth
	}
	// Only a timeout, a refused connection or a failed lookup is the
	// network; a TLS or certificate error is a configuration problem.
	var netErr net.Error
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) ||
		errors.As(err, &opErr) || errors.As(err, &dnsErr) {
		return FailureUnreachable
	}
	return FailureOther
}

// DescribeError classifies err and returns one line for the user that
// names the context. A credential failure gets the same advice whatever
// the plugin said, because the fix is the same.
func DescribeError(contextName string, err error) (string, string) {
	class := ClassifyError(err)
	switch class {
	case FailureAuth:
		msg := "context " + contextName + ": credentials expired or invalid, re-authenticate (e.g. run your kubelogin/oidc-login command) and retry"
		// A plugin error says more than a 401 does (a missing executable
		// is not fixed by logging in again). Only known client-go phrases
		// are quoted: other plugin errors can carry parts of its output,
		// such as a token, and the message lands in CI logs and reports.
		if cause := safePluginCause.FindString(err.Error()); cause != "" && !apierrors.IsUnauthorized(err) {
			msg += " (" + cause + ")"
		}
		return class, msg
	case FailureUnreachable:
		reason := err.Error()
		var urlErr *url.Error
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			reason = "timed out (API server not answering, or a credential plugin waiting for a login; see --timeout)"
		case errors.As(err, &urlErr):
			reason = urlErr.Err.Error()
		}
		return class, "context " + contextName + ": API server unreachable: " + oneLine(reason)
	}
	return class, "context " + contextName + ": " + oneLine(err.Error())
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// safePluginCause matches the client-go exec plugin errors that hold
// nothing from the plugin's output: the command name and exit code only.
var safePluginCause = regexp.MustCompile(`exec: executable \S+ (?:not found|failed with exit code -?\d+)|exec plugin (?:didn't return a (?:status field|token or cert/key pair)|returned only certificate or key, not both)`)

// KubeContexts lists the context names of the kubeconfig (explicit path,
// or the default loading rules), sorted.
func KubeContexts(kubeconfig string) ([]string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	raw, err := rules.Load()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	names := make([]string, 0, len(raw.Contexts))
	for name := range raw.Contexts {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}
