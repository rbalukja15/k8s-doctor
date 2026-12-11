package patch

import (
	"maps"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
)

// edit is a template's result: either the object changed in place, or a new
// object to add next to it.
type edit struct {
	create map[string]any
	// note is a caveat the reader should know before applying the patch.
	note string
}

// template drafts a fix for one finding on obj, a deep copy it may change.
// It returns false when it cannot draft one for this object.
type template func(obj map[string]any, f rules.Finding) (edit, bool)

// templates are the mechanical fixes, by rule ID. Rules without one get no
// patch: a value nobody can know (a memory request, a probe's HTTP path)
// is not guessed.
var templates = map[string]template{
	"image-pull-policy-stale": setTo("Always",
		"Every pod start now pulls the image. Pinning a version or digest (image-tag-mutable) is the lasting fix."),
	"security-privileged":           dropPrivileged,
	"security-privilege-escalation": setTo(false, ""),
	"security-root-filesystem-writable": setTo(true,
		"Paths the program writes to need an emptyDir volume mounted there, or the container fails at start."),
	"security-run-as-root":           runAsNonRoot,
	"resources-memory-limit-missing": memoryLimitFromRequest,
	"probe-readiness-missing":        tcpProbe,
	"probe-liveness-missing":         tcpProbe,
	"spread-missing":                 spreadByHostname,
	"pdb-missing":                    newPDB,
	"pdb-blocks-drain":               allowOneDisruption,
	"api-version-removed":            replaceAPIVersion,
}

// setTo sets the finding's field path to value.
func setTo(value any, note string) template {
	return func(obj map[string]any, f rules.Finding) (edit, bool) {
		return edit{note: note}, set(obj, f.FieldPath, value) == nil
	}
}

// dropPrivileged turns privileged off and, with it, privilege escalation:
// the escalation rule stays quiet while a container is privileged, so
// turning off only the first would uncover the second.
func dropPrivileged(obj map[string]any, f rules.Finding) (edit, bool) {
	sc := parent(f.FieldPath)
	return edit{note: "Whatever needed privileged mode (device access, kernel settings) stops working; grant specific capabilities instead."},
		set(obj, f.FieldPath, false) == nil && set(obj, sc+".allowPrivilegeEscalation", false) == nil
}

func runAsNonRoot(obj map[string]any, f rules.Finding) (edit, bool) {
	if f.Evidence["runAsUser"] == "0" {
		return edit{}, false // runAsUser: 0 is a choice someone made; do not flip it silently
	}
	return edit{note: "The pod refuses to start if the image's default user is root; set runAsUser to the image's non-root UID then."},
		set(obj, f.FieldPath, true) == nil
}

// memoryLimitFromRequest sets the memory limit to the container's memory
// request, the only value the manifest itself vouches for.
func memoryLimitFromRequest(obj map[string]any, f rules.Finding) (edit, bool) {
	container := parent(parent(parent(f.FieldPath))) // drop .resources.limits.memory
	req, ok := get(obj, container+".resources.requests.memory")
	if !ok {
		return edit{}, false
	}
	return edit{note: "The limit equals the request; raise it if the container needs headroom for spikes."},
		set(obj, f.FieldPath, req) == nil
}

// tcpProbe checks the container's port, only when it has exactly one TCP
// port: with several, the first is as likely a metrics port as the app's,
// and a liveness probe on the wrong port restarts healthy pods.
func tcpProbe(obj map[string]any, f rules.Finding) (edit, bool) {
	ports, _ := get(obj, parent(f.FieldPath)+".ports")
	list, _ := ports.([]any)
	var port any
	tcp := 0
	for _, p := range list {
		m, _ := p.(map[string]any)
		if proto, _ := m["protocol"].(string); proto != "" && proto != "TCP" {
			continue
		}
		if v, ok := m["containerPort"]; ok {
			port = v
			tcp++
		}
	}
	if tcp != 1 {
		return edit{}, false
	}
	probe := map[string]any{"tcpSocket": map[string]any{"port": port}, "periodSeconds": 10}
	note := "A TCP check only proves the port is open; an HTTP health endpoint is better where the app has one."
	if f.RuleID == "probe-liveness-missing" {
		// Without a delay, an app that takes longer than about 30s to open
		// its port is restarted before it is up, again and again.
		probe["initialDelaySeconds"] = 30
		note += " An app that takes longer than 30 seconds to open its port needs a startupProbe or a longer initialDelaySeconds, or it restarts in a loop."
	}
	return edit{note: note}, set(obj, f.FieldPath, probe) == nil
}

func selectorLabels(obj map[string]any) (map[string]any, bool) {
	v, ok := get(obj, "spec.selector.matchLabels")
	m, isMap := v.(map[string]any)
	return m, ok && isMap && len(m) > 0
}

func spreadByHostname(obj map[string]any, f rules.Finding) (edit, bool) {
	labels, ok := selectorLabels(obj)
	if !ok {
		return edit{}, false
	}
	constraint := map[string]any{
		"maxSkew":           1,
		"topologyKey":       "kubernetes.io/hostname",
		"whenUnsatisfiable": "ScheduleAnyway",
		"labelSelector":     map[string]any{"matchLabels": maps.Clone(labels)},
	}
	return edit{}, set(obj, f.FieldPath, []any{constraint}) == nil
}

func newPDB(obj map[string]any, f rules.Finding) (edit, bool) {
	labels, ok := selectorLabels(obj)
	if !ok {
		return edit{}, false
	}
	meta := map[string]any{"name": f.Resource.Name}
	if f.Resource.Namespace != "" {
		meta["namespace"] = f.Resource.Namespace
	}
	return edit{create: map[string]any{
		"apiVersion": "policy/v1",
		"kind":       "PodDisruptionBudget",
		"metadata":   meta,
		"spec": map[string]any{
			"maxUnavailable": 1,
			"selector":       map[string]any{"matchLabels": maps.Clone(labels)},
		},
	}}, true
}

func allowOneDisruption(obj map[string]any, _ rules.Finding) (edit, bool) {
	del(obj, "spec.minAvailable")
	return edit{note: "With a single replica, one disruption stops the app; run two or more replicas to stay up during drains."},
		set(obj, "spec.maxUnavailable", 1) == nil
}

func replaceAPIVersion(obj map[string]any, f rules.Finding) (edit, bool) {
	r := f.Evidence["replacement"]
	if r == "" {
		return edit{}, false
	}
	obj["apiVersion"] = r
	return edit{note: "Some fields changed between versions; the schema gate only proves the result is valid for " + r + "."}, true
}
