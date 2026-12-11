package cli

import (
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/report"
)

func TestContextStatus(t *testing.T) {
	for class, want := range map[string]string{
		collector.FailureAuth:        report.TargetAuthFailed,
		collector.FailureUnreachable: report.TargetUnreachable,
		collector.FailureOther:       report.TargetCollectFailed,
	} {
		if got := contextStatus(class); got != want {
			t.Errorf("contextStatus(%q) = %q, want %q", class, got, want)
		}
	}
}
