// Package correlate groups related findings under one root cause (#17).
// Grouping is deterministic: findings go together when they are about the
// same workload, and a group is named after the declared relation between
// its rules when one applies. The LLM never decides what belongs together;
// it may only write a narrative for a group that already exists.
package correlate

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strconv"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// Group is a set of findings with one root cause.
type Group struct {
	// ID is stable for the same subject: "G-" plus a hash of its reference.
	ID string
	// Subject is the workload (or other object) the findings are about.
	Subject  snapshot.ResourceRef
	Title    string
	Severity rules.Severity
	// FindingIDs keep the order the findings were given in.
	FindingIDs []string
	// Relations are the IDs of the declared relations that matched,
	// strongest first. Empty when the findings only share a subject.
	Relations []string
}

// Relation is a known link between rules: when every rule in Rules has a
// finding on the same subject, the findings share the cause in Title.
type Relation struct {
	ID    string
	Rules []string
	Title string
}

// Relations are the declared relations, strongest first. A matching
// relation names the group only when it covers the group's most severe
// finding; otherwise the title names that finding's rule, so a critical
// problem is never filed under a milder theme.
var Relations = []Relation{
	{
		"oom-unbounded-memory",
		[]string{"container-oomkilled", "resources-memory-limit-missing"},
		"Memory is unbounded and the container is being OOM-killed",
	},
	{
		"crashloop-oom",
		[]string{"pod-crashlooping", "container-oomkilled"},
		"Pods crashloop because they run out of memory",
	},
	{
		"hpa-without-requests",
		[]string{"hpa-missing-requests", "resources-requests-missing"},
		"The autoscaler cannot work without resource requests",
	},
	{
		"privileged-container",
		[]string{"security-privileged", "security-privilege-escalation"},
		"The container can take over its node",
	},
	{
		"unpinned-images",
		[]string{"image-tag-mutable", "image-pull-policy-stale"},
		"Pods of one workload can run different image versions",
	},
	{
		"unprotected-replicas",
		[]string{"pdb-missing", "spread-missing"},
		"Replicas are not protected against node loss or drains",
	},
	{
		"no-health-checks",
		[]string{"probe-liveness-missing", "probe-readiness-missing"},
		"Kubernetes cannot tell whether the pods are healthy",
	},
	{
		"excess-privilege",
		[]string{"security-run-as-root", "security-root-filesystem-writable"},
		"The container runs with more privilege than it needs",
	},
	{
		"no-resource-bounds",
		[]string{"resources-requests-missing", "resources-memory-limit-missing"},
		"The scheduler and the kernel have no resource bounds for it",
	},
}

// Groups correlates findings into groups of two or more about the same
// subject. A finding on a PodDisruptionBudget joins the one workload it
// selects; any other finding stays with its own resource. Groups come most
// severe first, then largest, then by ID.
func Groups(snap *snapshot.Snapshot, findings []rules.Finding) []Group {
	bySubject := map[snapshot.ResourceRef][]rules.Finding{}
	var order []snapshot.ResourceRef
	for _, f := range findings {
		s := subject(snap, f.Resource)
		if _, ok := bySubject[s]; !ok {
			order = append(order, s)
		}
		bySubject[s] = append(bySubject[s], f)
	}

	var out []Group
	for _, s := range order {
		fs := bySubject[s]
		if len(fs) < 2 {
			continue
		}
		g := Group{ID: groupID(s), Subject: s}
		ruleSeverity := map[string]rules.Severity{}
		ruleContainers := map[string]map[string]bool{}
		worstRule := ""
		for _, f := range fs {
			g.FindingIDs = append(g.FindingIDs, f.ID)
			if f.Severity > g.Severity {
				g.Severity, worstRule = f.Severity, f.RuleID
			}
			ruleSeverity[f.RuleID] = max(ruleSeverity[f.RuleID], f.Severity)
			if ruleContainers[f.RuleID] == nil {
				ruleContainers[f.RuleID] = map[string]bool{}
			}
			ruleContainers[f.RuleID][containerOf(f.FieldPath)] = true
		}
		for _, r := range Relations {
			if !allIn(r.Rules, ruleSeverity) || !sameContainer(r.Rules, ruleContainers) {
				continue
			}
			g.Relations = append(g.Relations, r.ID)
			if g.Title == "" && slices.ContainsFunc(r.Rules, func(id string) bool { return ruleSeverity[id] == g.Severity }) {
				g.Title = r.Title + " (" + s.String() + ")"
			}
		}
		if g.Title == "" {
			g.Title = worstRule + " and " + strconv.Itoa(len(fs)-1) + " more " + plural(len(fs)-1, "finding", "findings") + " on " + s.String()
		}
		out = append(out, g)
	}
	slices.SortStableFunc(out, func(a, b Group) int {
		switch {
		case a.Severity != b.Severity:
			return int(b.Severity) - int(a.Severity)
		case len(a.FindingIDs) != len(b.FindingIDs):
			return len(b.FindingIDs) - len(a.FindingIDs)
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	return out
}

// subject maps a finding's resource to what it is really about. A
// PodDisruptionBudget that selects exactly one workload is about that
// workload; one that selects none or several stays a subject of its own.
func subject(snap *snapshot.Snapshot, ref snapshot.ResourceRef) snapshot.ResourceRef {
	if snap == nil || ref.Kind != "PodDisruptionBudget" {
		return ref
	}
	for i := range snap.Spec.PodDisruptionBudgets {
		p := &snap.Spec.PodDisruptionBudgets[i]
		if p.Namespace != ref.Namespace || p.Name != ref.Name || len(p.Selector) == 0 {
			continue
		}
		var selected []snapshot.ResourceRef
		for j := range snap.Spec.Workloads {
			w := &snap.Spec.Workloads[j]
			if w.Namespace == p.Namespace && matches(p.Selector, w.Template.Labels) {
				selected = append(selected, w.Ref())
			}
		}
		if len(selected) == 1 {
			return selected[0]
		}
	}
	return ref
}

func matches(selector, labels map[string]string) bool {
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

var containerPattern = regexp.MustCompile(`(?:initContainers|containers)\[name=([^\]]+)\]`)

// containerOf returns the container a field path is about, or "" for a
// finding about the workload as a whole.
func containerOf(fieldPath string) string {
	if m := containerPattern.FindStringSubmatch(fieldPath); m != nil {
		return m[1]
	}
	return ""
}

// sameContainer reports whether the relation's rules can be about one
// container: some container has a finding from every rule, where a
// workload-level finding counts for every container. An OOM kill in one
// container and a missing limit in another are not one cause.
func sameContainer(ids []string, byRule map[string]map[string]bool) bool {
	candidates := map[string]bool{}
	for _, id := range ids {
		for c := range byRule[id] {
			candidates[c] = true
		}
	}
	for c := range candidates {
		ok := true
		for _, id := range ids {
			if !byRule[id][c] && !byRule[id][""] && c != "" {
				ok = false
				break
			}
			if c == "" && !byRule[id][""] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func allIn(ids []string, set map[string]rules.Severity) bool {
	for _, id := range ids {
		if _, ok := set[id]; !ok {
			return false
		}
	}
	return true
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func groupID(s snapshot.ResourceRef) string {
	sum := sha256.Sum256([]byte(s.String()))
	return "G-" + hex.EncodeToString(sum[:])[:12]
}
