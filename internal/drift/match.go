// Package drift compares two kustomize overlays of the same application:
// two environments (staging and prod), or two tenants in one environment.
// This file matches objects across the overlays; comparing matched objects
// field by field is #29.
package drift

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// RuleResourceMissing is the rule ID of an object that exists in one
// overlay only.
const RuleResourceMissing = "drift-resource-missing"

// overlayNamespace is the identity name of the Namespace object an overlay
// sets with its namespace field.
const overlayNamespace = "(overlay namespace)"

// Identity is what makes two objects in different overlays the same
// object: their kind and the name they have in their source files, before
// kustomize added prefixes, suffixes, generator hashes and a namespace.
type Identity struct {
	Kind string
	Name string
	// Namespace is set only when two objects in one overlay share a kind
	// and source name, which a namespace change would otherwise merge.
	Namespace string
}

func (i Identity) String() string {
	if i.Namespace != "" {
		return i.Kind + "/" + i.Namespace + "/" + i.Name
	}
	return i.Kind + "/" + i.Name
}

// Pair is one object found in both overlays.
type Pair struct {
	Identity Identity
	Base     snapshot.ResourceRef
	Target   snapshot.ResourceRef
}

// Matches is the result of matching two overlays.
type Matches struct {
	Pairs        []Pair
	OnlyInBase   []Object
	OnlyInTarget []Object
}

// Object is an object found in one overlay only.
type Object struct {
	Identity Identity
	Ref      snapshot.ResourceRef
}

// Match pairs the objects of two manifest snapshots by identity.
func Match(base, target *snapshot.Snapshot) Matches {
	bRefs, bIDs := sourceIdentities(base)
	tRefs, tIDs := sourceIdentities(target)
	// A kind and source name that repeats in either overlay is told apart
	// by namespace in both, so the two overlays use the same identities.
	repeated := repeats(bIDs)
	for id := range repeats(tIDs) {
		repeated[id] = true
	}
	b, t := identities(bRefs, bIDs, repeated), identities(tRefs, tIDs, repeated)
	var m Matches
	for _, id := range sortedKeys(b) {
		if ref, ok := t[id]; ok {
			m.Pairs = append(m.Pairs, Pair{Identity: id, Base: b[id], Target: ref})
		} else {
			m.OnlyInBase = append(m.OnlyInBase, Object{Identity: id, Ref: b[id]})
		}
	}
	for _, id := range sortedKeys(t) {
		if _, ok := b[id]; !ok {
			m.OnlyInTarget = append(m.OnlyInTarget, Object{Identity: id, Ref: t[id]})
		}
	}
	return m
}

// Findings reports every object that exists in one overlay only, against
// the overlay that has it: a base-only object's Resource is in the base. baseName and targetName label the overlays.
func (m Matches) Findings(baseName, targetName string) []rules.Finding {
	var out []rules.Finding
	add := func(o Object, in, missing string) {
		out = append(out, rules.Finding{
			// The ID includes the side, since a base-only and a target-only
			// object can share a built name.
			ID:        rules.FindingID(RuleResourceMissing, o.Ref, "metadata.name@"+in),
			RuleID:    RuleResourceMissing,
			Severity:  SeverityResourceMissing,
			Resource:  o.Ref,
			FieldPath: "metadata.name",
			Message:   fmt.Sprintf("%s %s exists only in %s, not in %s", o.Identity.Kind, o.Identity.Name, in, missing),
			Evidence:  map[string]string{"identity": o.Identity.String(), "onlyIn": in, "missingFrom": missing},
		})
	}
	for _, o := range m.OnlyInBase {
		add(o, baseName, targetName)
	}
	for _, o := range m.OnlyInTarget {
		add(o, targetName, baseName)
	}
	return out
}

// sourceIdentities lists every object in a snapshot with its identity
// before namespaces are considered.
func sourceIdentities(s *snapshot.Snapshot) ([]snapshot.ResourceRef, []Identity) {
	var origins map[string]string
	var namespace string
	if o := s.Source.Overlay; o != nil {
		origins, namespace = o.Origins, o.Namespace
	}
	refs := objectRefs(&s.Spec)
	ids := make([]Identity, len(refs))
	for i, r := range refs {
		name := r.Name
		if o, ok := origins[r.String()]; ok {
			name = o
		}
		if r.Kind == "Namespace" && namespace != "" && r.Name == namespace {
			// The overlay's own namespace: the same object in every overlay
			// whatever it is called.
			name = overlayNamespace
		}
		ids[i] = Identity{Kind: r.Kind, Name: name}
	}
	return refs, ids
}

// repeats returns the identities that occur more than once.
func repeats(ids []Identity) map[Identity]bool {
	count := map[Identity]int{}
	for _, id := range ids {
		count[id]++
	}
	out := map[Identity]bool{}
	for id, n := range count {
		if n > 1 {
			out[id] = true
		}
	}
	return out
}

// identities indexes objects by identity, adding the namespace to the
// identities in repeated.
func identities(refs []snapshot.ResourceRef, ids []Identity, repeated map[Identity]bool) map[Identity]snapshot.ResourceRef {
	ids = slices.Clone(ids)
	nsCount := map[Identity]int{}
	for i, r := range refs {
		if repeated[ids[i]] {
			ids[i].Namespace = r.Namespace
			nsCount[ids[i]]++
		}
	}
	out := make(map[Identity]snapshot.ResourceRef, len(refs))
	for i, r := range refs {
		id := ids[i]
		if nsCount[id] > 1 {
			// Same kind, source name and namespace, so only the built name
			// tells them apart. They then match only an object with that
			// built name, rather than one silently replacing the other.
			id.Name = r.Name
		}
		out[id] = r
	}
	return out
}

// objectRefs lists every object the snapshot models.
func objectRefs(s *snapshot.Spec) []snapshot.ResourceRef {
	var out []snapshot.ResourceRef
	walk(s, func(ref snapshot.ResourceRef, _ any) { out = append(out, ref) })
	return out
}

// walk calls fn for every object the snapshot models, with its ref and the
// snapshot value. Matching and diffing both use it, so a kind added here
// is matched and diffed alike.
func walk(s *snapshot.Spec, fn func(ref snapshot.ResourceRef, v any)) {
	ref := func(kind string, m snapshot.ObjectMeta) snapshot.ResourceRef {
		return snapshot.ResourceRef{Kind: kind, Namespace: m.Namespace, Name: m.Name}
	}
	for i := range s.Namespaces {
		fn(snapshot.ResourceRef{Kind: "Namespace", Name: s.Namespaces[i].Name}, s.Namespaces[i])
	}
	for i := range s.Workloads {
		fn(s.Workloads[i].Ref(), s.Workloads[i])
	}
	for i := range s.Services {
		fn(ref("Service", s.Services[i].ObjectMeta), s.Services[i])
	}
	for i := range s.PodDisruptionBudgets {
		fn(ref("PodDisruptionBudget", s.PodDisruptionBudgets[i].ObjectMeta), s.PodDisruptionBudgets[i])
	}
	for i := range s.HorizontalPodAutoscalers {
		fn(ref("HorizontalPodAutoscaler", s.HorizontalPodAutoscalers[i].ObjectMeta), s.HorizontalPodAutoscalers[i])
	}
	for i := range s.ConfigMaps {
		fn(ref("ConfigMap", s.ConfigMaps[i].ObjectMeta), s.ConfigMaps[i])
	}
	for i := range s.Secrets {
		fn(ref("Secret", s.Secrets[i].ObjectMeta), s.Secrets[i])
	}
}

func sortedKeys(m map[Identity]snapshot.ResourceRef) []Identity {
	keys := make([]Identity, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b Identity) int { return cmp.Compare(a.String(), b.String()) })
	return keys
}
