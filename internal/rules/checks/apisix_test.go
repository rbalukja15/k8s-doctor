package checks

import (
	"errors"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
)

func TestMutationRouteParams(t *testing.T) {
	rule := newMutationRouteUnscoped().(mutationRouteUnscoped)
	if _, err := rule.WithParams(nil); !errors.Is(err, rules.ErrParamsRequired) {
		t.Errorf("nil params: got %v", err)
	}
	if _, err := rule.WithParams(&mutationParams{}); err == nil {
		t.Error("missing authzPlugin accepted")
	}
	if _, err := rule.WithParams(&mutationParams{AuthzPlugin: "authz-keycloak", ConfigKeys: []string{"[bad"}}); err == nil {
		t.Error("bad configKeys pattern accepted")
	}
	r, err := rule.WithParams(&mutationParams{AuthzPlugin: "authz-keycloak"})
	if err != nil {
		t.Fatal(err)
	}
	p := r.(mutationRouteUnscoped).params
	if p.PermissionsField != "permissions" || p.ScopeSeparator != "#" || len(p.ConfigKeys) != 1 || p.ConfigKeys[0] != "apisix.yaml" {
		t.Errorf("defaults not applied: %+v", p)
	}
}
