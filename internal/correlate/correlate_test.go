package correlate_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rbalukja15/k8s-doctor/internal/correlate"
	"github.com/rbalukja15/k8s-doctor/internal/fixtures"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/rules/checks"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

func workload(kind, ns, name string, labels map[string]string) snapshot.Workload {
	return snapshot.Workload{
		Kind: kind, ObjectMeta: snapshot.ObjectMeta{Namespace: ns, Name: name},
		Template: snapshot.PodTemplate{Labels: labels},
	}
}

func finding(rule string, sev rules.Severity, ref snapshot.ResourceRef, path string) rules.Finding {
	return rules.Finding{ID: rules.FindingID(rule, ref, path), RuleID: rule, Severity: sev, Resource: ref, FieldPath: path}
}

func ref(kind, name string) snapshot.ResourceRef {
	return snapshot.ResourceRef{Kind: kind, Namespace: "shop", Name: name}
}

func TestGroups(t *testing.T) {
	snap := &snapshot.Snapshot{Spec: snapshot.Spec{
		Workloads: []snapshot.Workload{
			workload("Deployment", "shop", "web", map[string]string{"app": "web"}),
			workload("Deployment", "shop", "api", map[string]string{"app": "api"}),
			workload("Deployment", "shop", "lone", map[string]string{"app": "lone"}),
		},
		PodDisruptionBudgets: []snapshot.PodDisruptionBudget{
			{ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "web"}, Selector: map[string]string{"app": "web"}},
			{ObjectMeta: snapshot.ObjectMeta{Namespace: "shop", Name: "everything"}, Selector: map[string]string{}},
		},
	}}
	web, api, lone := ref("Deployment", "web"), ref("Deployment", "api"), ref("Deployment", "lone")
	fs := []rules.Finding{
		finding("container-oomkilled", rules.SeverityHigh, api, "c"),
		finding("pdb-blocks-drain", rules.SeverityHigh, ref("PodDisruptionBudget", "web"), "spec.maxUnavailable"),
		finding("pdb-blocks-drain", rules.SeverityHigh, ref("PodDisruptionBudget", "everything"), "spec.maxUnavailable"),
		finding("resources-memory-limit-missing", rules.SeverityMedium, api, "c"),
		finding("image-tag-mutable", rules.SeverityMedium, web, "c"),
		finding("probe-liveness-missing", rules.SeverityLow, api, "c"),
		finding("probe-readiness-missing", rules.SeverityMedium, lone, "c"),
	}
	got := correlate.Groups(snap, fs)
	if len(got) != 2 {
		t.Fatalf("got %d groups: %+v", len(got), got)
	}
	// api has three findings, web two: both high, so api comes first.
	g := got[0]
	if g.Subject != api || g.Severity != rules.SeverityHigh || len(g.FindingIDs) != 3 {
		t.Errorf("first group = %+v", g)
	}
	if g.Title != "Memory is unbounded and the container is being OOM-killed (Deployment/shop/api)" ||
		!slices.Equal(g.Relations, []string{"oom-unbounded-memory"}) {
		t.Errorf("api group title %q, relations %v", g.Title, g.Relations)
	}
	if !slices.Equal(g.FindingIDs, []string{fs[0].ID, fs[3].ID, fs[5].ID}) {
		t.Errorf("api group findings %v", g.FindingIDs)
	}
	// The PDB that selects only web joins web; the one selecting all stays apart.
	w := got[1]
	if w.Subject != web || !slices.Equal(w.FindingIDs, []string{fs[1].ID, fs[4].ID}) {
		t.Errorf("web group = %+v", w)
	}
	if w.Title != "pdb-blocks-drain and 1 more finding on Deployment/shop/web" {
		t.Errorf("web title %q", w.Title)
	}
	if !strings.HasPrefix(g.ID, "G-") || g.ID == w.ID {
		t.Errorf("ids %q %q", g.ID, w.ID)
	}
	if again := correlate.Groups(snap, fs); again[0].ID != g.ID || again[1].ID != w.ID {
		t.Error("group IDs are not stable")
	}
}

// TestGroupsTitleFollowsWorstFinding checks a mild relation does not name a
// group whose worst finding it does not cover.
func TestGroupsTitleFollowsWorstFinding(t *testing.T) {
	web := ref("Deployment", "web")
	fs := []rules.Finding{
		finding("security-privileged", rules.SeverityCritical, web, "a"),
		finding("pdb-missing", rules.SeverityMedium, web, "b"),
		finding("spread-missing", rules.SeverityLow, web, "c"),
	}
	g := correlate.Groups(nil, fs)[0]
	if g.Title != "security-privileged and 2 more findings on Deployment/shop/web" {
		t.Errorf("title %q", g.Title)
	}
	if !slices.Equal(g.Relations, []string{"unprotected-replicas"}) {
		t.Errorf("relations %v", g.Relations)
	}
}

// TestGroupsOverFixtures checks every grouped finding exists, appears in one
// group only, and groups are ordered most severe first.
func TestGroupsOverFixtures(t *testing.T) {
	all, err := fixtures.Discover("../../fixtures")
	if err != nil {
		t.Fatal(err)
	}
	engine, err := rules.NewEngine(checks.Registry(), nil)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, fx := range all {
		snap, err := fx.Snapshot()
		if err != nil {
			continue
		}
		fs := engine.Run(snap).Findings
		ids := map[string]rules.Severity{}
		for _, f := range fs {
			ids[f.ID] = f.Severity
		}
		seen := map[string]bool{}
		groups := correlate.Groups(snap, fs)
		for i, g := range groups {
			total++
			if i > 0 && g.Severity > groups[i-1].Severity {
				t.Errorf("%s: group %s is more severe than the one before it", fx.Name, g.ID)
			}
			if len(g.FindingIDs) < 2 {
				t.Errorf("%s: group %s has %d findings", fx.Name, g.ID, len(g.FindingIDs))
			}
			for _, id := range g.FindingIDs {
				if _, ok := ids[id]; !ok || seen[id] {
					t.Errorf("%s: group %s lists %s unknown or twice", fx.Name, g.ID, id)
				}
				seen[id] = true
			}
		}
		if fx.Expected.Kind == "clean" && len(groups) > 0 {
			t.Errorf("%s: clean fixture has groups", fx.Name)
		}
	}
	if total == 0 {
		t.Fatal("no groups formed over the fixtures")
	}
}

// TestRelationsNameRealRules keeps the relation table in step with the rule
// set: a renamed rule would otherwise make a relation silently never match.
func TestRelationsNameRealRules(t *testing.T) {
	reg := checks.Registry()
	seen := map[string]bool{}
	for _, r := range correlate.Relations {
		if seen[r.ID] {
			t.Errorf("relation %s is declared twice", r.ID)
		}
		seen[r.ID] = true
		if len(r.Rules) < 2 {
			t.Errorf("relation %s links fewer than two rules", r.ID)
		}
		for _, id := range r.Rules {
			if _, ok := reg.Get(id); !ok {
				t.Errorf("relation %s names unknown rule %q", r.ID, id)
			}
		}
	}
}

// TestRelationsNeedOneContainer: an OOM kill in one container and a
// missing memory limit in another are not one cause, while the same two
// findings on one container are; a workload-level finding joins any
// container.
func TestRelationsNeedOneContainer(t *testing.T) {
	snap := &snapshot.Snapshot{Spec: snapshot.Spec{Workloads: []snapshot.Workload{workload("StatefulSet", "shop", "api", nil)}}}
	api := ref("StatefulSet", "api")
	const c = "spec.template.spec.containers[name=%s].resources.limits.memory"
	relations := func(fs ...rules.Finding) []string {
		got := correlate.Groups(snap, fs)
		if len(got) != 1 {
			t.Fatalf("got %d groups", len(got))
		}
		return got[0].Relations
	}
	if r := relations(
		finding("container-oomkilled", rules.SeverityHigh, api, fmt.Sprintf(c, "app")),
		finding("resources-memory-limit-missing", rules.SeverityMedium, api, fmt.Sprintf(c, "sidecar")),
	); slices.Contains(r, "oom-unbounded-memory") {
		t.Errorf("different containers: relations %v", r)
	}
	if r := relations(
		finding("container-oomkilled", rules.SeverityHigh, api, fmt.Sprintf(c, "app")),
		finding("resources-memory-limit-missing", rules.SeverityMedium, api, fmt.Sprintf(c, "sidecar")),
		finding("resources-memory-limit-missing", rules.SeverityMedium, api, fmt.Sprintf(c, "app")),
	); !slices.Contains(r, "oom-unbounded-memory") {
		t.Errorf("same container: relations %v", r)
	}
	if r := relations(
		finding("pdb-missing", rules.SeverityMedium, api, "spec"),
		finding("spread-missing", rules.SeverityMedium, api, "spec.template.spec.topologySpreadConstraints"),
	); !slices.Contains(r, "unprotected-replicas") {
		t.Errorf("workload-level: relations %v", r)
	}
}
