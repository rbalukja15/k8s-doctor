package collector

import (
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// inspector keeps ConfigMap values while a build is read, and only when
// the user named keys to inspect (ADR-0003). The values of keys that do not
// match stay in memory only to resolve ${VAR} placeholders, and are dropped
// with the builder.
type inspector struct {
	patterns []string
	// values is keyed by namespace/name, then by key.
	values map[string]map[string]string
}

func newInspector(patterns []string) *inspector {
	if len(patterns) == 0 {
		return nil
	}
	return &inspector{patterns: patterns, values: map[string]map[string]string{}}
}

// configMapValues decodes only what the inspector needs from a ConfigMap.
type configMapValues struct {
	metav1.ObjectMeta `json:"metadata"`
	Data              map[string]string `json:"data"`
}

func (in *inspector) add(namespace, name string, data map[string]string) {
	if len(data) > 0 {
		in.values[namespace+"/"+name] = data
	}
}

func (in *inspector) matches(key string) bool {
	for _, p := range in.patterns {
		if ok, _ := path.Match(p, key); ok {
			return true
		}
	}
	return false
}

var placeholder = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// inspect returns the matching values, sorted, with their placeholders
// resolved against the workloads and Secrets of spec.
func (in *inspector) inspect(spec *snapshot.Spec) []snapshot.InspectedValue {
	var out []snapshot.InspectedValue
	for ref, data := range in.values {
		ns, name := splitRef(ref)
		for key, value := range data {
			if !in.matches(key) {
				continue
			}
			v := snapshot.InspectedValue{Namespace: ns, ConfigMap: name, Key: key, Value: scrubString(value)}
			var seen []string
			for _, m := range placeholder.FindAllStringSubmatch(value, -1) {
				if !slices.Contains(seen, m[1]) {
					seen = append(seen, m[1])
					v.Placeholders = append(v.Placeholders, in.resolve(spec, ns, name, m[1]))
				}
			}
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.ConfigMap != b.ConfigMap {
			return a.ConfigMap < b.ConfigMap
		}
		return a.Key < b.Key
	})
	return out
}

func splitRef(ref string) (namespace, name string) {
	namespace, name, _ = strings.Cut(ref, "/")
	return namespace, name
}

// resolve finds where the variable comes from in the containers that use
// the ConfigMap (or, when none does, in every container of its namespace):
// an env entry of that name, else an envFrom source with that key after
// its prefix. When the containers disagree, nothing is guessed and the
// placeholder is unknown. A value is copied out only from a key that
// inspect.configMapKeys names.
func (in *inspector) resolve(spec *snapshot.Spec, namespace, configMap, name string) snapshot.Placeholder {
	var users, all []*snapshot.Container
	for i := range spec.Workloads {
		w := &spec.Workloads[i]
		if w.Namespace != namespace {
			continue
		}
		containers := podContainers(&w.Template.Spec)
		all = append(all, containers...)
		if usesConfigMap(&w.Template.Spec, containers, configMap) {
			users = append(users, containers...)
		}
	}
	if len(users) == 0 {
		users = all
	}
	var found []snapshot.Placeholder
	for _, c := range users {
		if p, ok := in.fromContainer(spec, c, namespace, name); ok && !slices.Contains(found, p) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedUnknown}
	case 1:
		return found[0]
	}
	return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedUnknown, From: "ambiguous: containers set it differently"}
}

// fromContainer resolves the variable from one container, and false when
// the container does not set it.
func (in *inspector) fromContainer(spec *snapshot.Spec, c *snapshot.Container, namespace, name string) (snapshot.Placeholder, bool) {
	fromConfigMap := func(ref, key string) snapshot.Placeholder {
		from := "ConfigMap/" + namespace + "/" + ref + ":" + key
		v, ok := in.values[namespace+"/"+ref][key]
		switch {
		case !ok:
			return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedUnknown, From: from}
		case !in.matches(key):
			return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedNotInspected, From: from}
		}
		return snapshot.Placeholder{Name: name, Value: scrubString(v), From: from}
	}
	for _, e := range c.Env {
		if e.Name != name {
			continue
		}
		switch e.SourceType {
		case "configMapKeyRef":
			return fromConfigMap(e.Ref, e.Key), true
		case "secretKeyRef":
			return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedSecret, From: "Secret/" + namespace + "/" + e.Ref + ":" + e.Key}, true
		case "value":
			// Literal env values are dropped when the workload is read.
			return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedUnknown, From: "literal"}, true
		default:
			return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedUnknown, From: e.SourceType}, true
		}
	}
	// envFrom sources are applied in order and a later one wins, so the
	// last one that has the key is the source.
	for j := len(c.EnvFrom) - 1; j >= 0; j-- {
		e := c.EnvFrom[j]
		key, ok := strings.CutPrefix(name, e.Prefix)
		if !ok {
			continue
		}
		switch e.SourceType {
		case "configMapRef":
			if _, has := in.values[namespace+"/"+e.Ref][key]; has {
				return fromConfigMap(e.Ref, key), true
			}
		case "secretRef":
			if secretHasKey(spec, namespace, e.Ref, key) {
				return snapshot.Placeholder{Name: name, Unresolved: snapshot.UnresolvedSecret, From: "Secret/" + namespace + "/" + e.Ref + ":" + key}, true
			}
		}
	}
	return snapshot.Placeholder{}, false
}

func podContainers(p *snapshot.PodSpec) []*snapshot.Container {
	out := make([]*snapshot.Container, 0, len(p.InitContainers)+len(p.Containers))
	for i := range p.InitContainers {
		out = append(out, &p.InitContainers[i])
	}
	for i := range p.Containers {
		out = append(out, &p.Containers[i])
	}
	return out
}

func usesConfigMap(p *snapshot.PodSpec, containers []*snapshot.Container, name string) bool {
	for _, v := range p.Volumes {
		if v.Type == "configMap" && v.Source == name {
			return true
		}
	}
	for _, c := range containers {
		for _, e := range c.EnvFrom {
			if e.SourceType == "configMapRef" && e.Ref == name {
				return true
			}
		}
		for _, e := range c.Env {
			if e.SourceType == "configMapKeyRef" && e.Ref == name {
				return true
			}
		}
	}
	return false
}

// secretHasKey reports whether a Secret, or the Secret a SealedSecret
// creates, in the namespace has the key. Only key names are known.
func secretHasKey(spec *snapshot.Spec, namespace, name, key string) bool {
	for i := range spec.Secrets {
		s := &spec.Secrets[i]
		if s.Namespace == namespace && s.Name == name && slices.Contains(s.Keys, key) {
			return true
		}
	}
	for i := range spec.SealedSecrets {
		s := &spec.SealedSecrets[i]
		if s.Namespace == namespace && s.SecretName() == name && slices.Contains(s.Keys, key) {
			return true
		}
	}
	return false
}
