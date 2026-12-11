package collector

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/types"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"

	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// kustomizationFiles are the file names kustomize recognizes.
var kustomizationFiles = []string{"kustomization.yaml", "kustomization.yml", "Kustomization"}

// Manifests collects a snapshot from a directory without a cluster.
//
// If dir holds a kustomization it is built in-process with the kustomize
// krusty API, exactly as `kustomize build dir` would, and the overlay's
// namePrefix, nameSuffix and namespace are recorded for drift matching.
// Otherwise every .yaml, .yml and .json file under dir is parsed as plain
// manifests. Helm charts are out of scope; render them first.
//
// Objects of kinds the snapshot does not model are ignored. Secret values
// are discarded while parsing and never reach the snapshot.
func Manifests(dir string) (*snapshot.Snapshot, error) {
	return ManifestsWith(dir, ManifestOptions{})
}

// Load restrictor values, as kustomize's --load-restrictor names them in
// short.
const (
	// LoadRootOnly lets a kustomization read files only in or below its
	// own directory. It is kustomize's default.
	LoadRootOnly = "rootOnly"
	// LoadNone lets a kustomization read files anywhere, as
	// --load-restrictor=LoadRestrictionsNone does.
	LoadNone = "none"
)

// ParseLoadRestrictor accepts rootOnly or none, and kustomize's long names
// LoadRestrictionsRootOnly and LoadRestrictionsNone. "" means rootOnly.
func ParseLoadRestrictor(v string) (string, error) {
	switch v {
	case "", LoadRootOnly, "LoadRestrictionsRootOnly":
		return LoadRootOnly, nil
	case LoadNone, "LoadRestrictionsNone":
		return LoadNone, nil
	}
	return "", fmt.Errorf("load restrictor must be rootOnly or none, got %q", v)
}

// ManifestOptions tune how a kustomization is built.
type ManifestOptions struct {
	// LoadRestrictor is LoadRootOnly (the default when empty) or LoadNone.
	LoadRestrictor string
	// InspectKeys are inspect.configMapKeys: path.Match patterns on the
	// ConfigMap keys whose values go into the snapshot's inspected
	// section. Empty keeps no ConfigMap value at all.
	InspectKeys []string
}

// ManifestsWith is Manifests with build options.
func ManifestsWith(dir string, opts ManifestOptions) (*snapshot.Snapshot, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	snap := &snapshot.Snapshot{
		SchemaVersion: snapshot.SchemaVersion,
		Mode:          snapshot.ModeManifest,
		Source:        snapshot.Source{Path: filepath.ToSlash(filepath.Clean(dir))},
	}

	if kfile := KustomizationFile(dir); kfile != "" {
		overlay, err := readOverlay(dir, kfile)
		if err != nil {
			return nil, err
		}
		snap.Source.Overlay = overlay
	}
	docs, err := DocumentsWith(dir, opts)
	if err != nil {
		return nil, err
	}
	b := newBuilder()
	b.insp = newInspector(opts.InspectKeys)
	for _, doc := range docs {
		if err := b.addDocument(doc); err != nil {
			return nil, err
		}
	}
	snap.Spec = b.spec()
	if b.insp != nil {
		snap.Inspected = b.insp.inspect(&snap.Spec)
	}
	if snap.Source.Overlay != nil {
		refs := make([]string, 0, len(b.seen))
		for r := range b.seen {
			refs = append(refs, r)
		}
		if snap.Source.Overlay.Origins, err = origins(dir, refs); err != nil {
			return nil, err
		}
	}
	if err := snap.Validate(); err != nil {
		return nil, err
	}
	return snap, nil
}

// Documents returns the objects under dir as JSON documents, one per
// object, in the order Manifests reads them: the kustomize build output when
// dir holds a kustomization, otherwise every manifest file. Patch drafting
// (#18) edits these and rebuilds a spec with Spec.
func Documents(dir string) ([][]byte, error) {
	return DocumentsWith(dir, ManifestOptions{})
}

// DocumentsWith is Documents with build options.
func DocumentsWith(dir string, opts ManifestOptions) ([][]byte, error) {
	if KustomizationFile(dir) != "" {
		return buildKustomization(dir, opts)
	}
	return readPlainDir(dir)
}

// Spec builds the snapshot spec from JSON documents, as Manifests does.
func Spec(docs [][]byte) (snapshot.Spec, error) {
	b := newBuilder()
	for _, doc := range docs {
		if err := b.addDocument(doc); err != nil {
			return snapshot.Spec{}, err
		}
	}
	return b.spec(), nil
}

// KustomizationFile returns the name of the kustomization file in dir, or
// "" if dir holds none.
func KustomizationFile(dir string) string {
	for _, name := range kustomizationFiles {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return name
		}
	}
	return ""
}

// readOverlay reads the identity-changing fields of a kustomization.
func readOverlay(dir, kfile string) (*snapshot.Overlay, error) {
	data, err := os.ReadFile(filepath.Join(dir, kfile))
	if err != nil {
		return nil, err
	}
	var k struct {
		NamePrefix string `json:"namePrefix"`
		NameSuffix string `json:"nameSuffix"`
		Namespace  string `json:"namespace"`
	}
	if err := yaml.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, kfile), err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return &snapshot.Overlay{
		Name:       filepath.Base(abs),
		NamePrefix: k.NamePrefix,
		NameSuffix: k.NameSuffix,
		Namespace:  k.Namespace,
	}, nil
}

// buildMu serializes kustomize builds. kustomize keeps its OpenAPI schema
// in package globals that it fills lazily, with no locking, so two builds
// at once race (go test -race shows it on check --root).
var buildMu sync.Mutex

func buildKustomization(dir string, opts ManifestOptions) ([][]byte, error) {
	lr, err := ParseLoadRestrictor(opts.LoadRestrictor)
	if err != nil {
		return nil, err
	}
	kopts := krusty.MakeDefaultOptions()
	if lr == LoadNone {
		kopts.LoadRestrictions = types.LoadRestrictionsNone
	}
	k := krusty.MakeKustomizer(kopts)
	out, err := func() ([]byte, error) {
		buildMu.Lock()
		defer buildMu.Unlock()
		resMap, err := k.Run(filesys.MakeFsOnDisk(), dir)
		if err != nil {
			return nil, fmt.Errorf("kustomize build %s: %w", dir, err)
		}
		return resMap.AsYaml()
	}()
	if err != nil {
		return nil, err
	}
	return SplitDocuments(out)
}

// readPlainDir parses every manifest file under dir in lexical order. A
// nested kustomization is an error: its resources would be read raw,
// without the overlay applied, which is never what the user meant.
func readPlainDir(dir string) ([][]byte, error) {
	var docs [][]byte
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if path != dir && KustomizationFile(path) != "" {
				return fmt.Errorf("%s contains a kustomization; pass that directory (or an overlay) to analyze it built", path)
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".yaml", ".yml", ".json":
		default:
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fileDocs, err := SplitDocuments(data)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		docs = append(docs, fileDocs...)
		return nil
	})
	return docs, err
}

// SplitDocuments splits a multi-document YAML (or a JSON) stream and
// converts each non-empty document to JSON.
func SplitDocuments(data []byte) ([][]byte, error) {
	r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(data)))
	var docs [][]byte
	for {
		raw, err := r.Read()
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		js, err := yaml.YAMLToJSON(raw)
		if err != nil {
			return nil, err
		}
		if t := bytes.TrimSpace(js); len(t) == 0 || bytes.Equal(t, []byte("null")) {
			continue
		}
		docs = append(docs, js)
	}
}

// builder accumulates normalized objects and rejects duplicates.
type builder struct {
	s    snapshot.Spec
	seen map[string]bool
	// insp is nil unless ConfigMap keys are inspected.
	insp *inspector
}

func newBuilder() *builder { return &builder{seen: map[string]bool{}} }

func (b *builder) addDocument(doc []byte) error {
	var tm metav1.TypeMeta
	if err := json.Unmarshal(doc, &tm); err != nil {
		return err
	}
	if tm.Kind == "List" {
		var list struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(doc, &list); err != nil {
			return err
		}
		for _, item := range list.Items {
			if err := b.addDocument(item); err != nil {
				return err
			}
		}
		return nil
	}
	err := b.add(tm, doc)
	if err != nil {
		return fmt.Errorf("%s %s: %w", tm.APIVersion, tm.Kind, err)
	}
	return nil
}

func (b *builder) add(tm metav1.TypeMeta, doc []byte) error {
	group := tm.GroupVersionKind().Group
	switch {
	case group == "apps" && tm.Kind == snapshot.KindDeployment,
		group == "extensions" && tm.Kind == snapshot.KindDeployment:
		var o appsv1.Deployment
		return decodeInto(doc, &o, func() error { return b.addWorkload(Deployment(tm.APIVersion, &o)) })
	case group == "apps" && tm.Kind == snapshot.KindStatefulSet:
		var o appsv1.StatefulSet
		return decodeInto(doc, &o, func() error { return b.addWorkload(StatefulSet(tm.APIVersion, &o)) })
	case (group == "apps" || group == "extensions") && tm.Kind == snapshot.KindDaemonSet:
		var o appsv1.DaemonSet
		return decodeInto(doc, &o, func() error { return b.addWorkload(DaemonSet(tm.APIVersion, &o)) })
	case group == "batch" && tm.Kind == snapshot.KindJob:
		var o batchv1.Job
		return decodeInto(doc, &o, func() error { return b.addWorkload(Job(tm.APIVersion, &o)) })
	case group == "batch" && tm.Kind == snapshot.KindCronJob:
		var o batchv1.CronJob
		return decodeInto(doc, &o, func() error { return b.addWorkload(CronJob(tm.APIVersion, &o)) })
	case group == "" && tm.Kind == "Service":
		var o corev1.Service
		return decodeInto(doc, &o, func() error {
			s := Service(&o)
			return b.addObject("Service", s.Namespace, s.Name, func() { b.s.Services = append(b.s.Services, s) })
		})
	case group == "" && tm.Kind == "Namespace":
		var o corev1.Namespace
		return decodeInto(doc, &o, func() error {
			n := Namespace(&o)
			return b.addObject("Namespace", "", n.Name, func() { b.s.Namespaces = append(b.s.Namespaces, n) })
		})
	case group == "" && tm.Kind == "ConfigMap":
		var o configMapKeys
		return decodeInto(doc, &o, func() error {
			c := configRef(o.ObjectMeta, "", o.keys())
			if b.insp != nil {
				// ADR-0003 rule 3, applied after decoding: only with
				// inspect keys configured are values read at all.
				var v configMapValues
				if err := json.Unmarshal(doc, &v); err != nil {
					return err
				}
				b.insp.add(c.Namespace, c.Name, v.Data)
			}
			return b.addObject("ConfigMap", c.Namespace, c.Name, func() { b.s.ConfigMaps = append(b.s.ConfigMaps, c) })
		})
	case group == "" && tm.Kind == "Secret":
		var o secretKeys
		return decodeInto(doc, &o, func() error {
			c := configRef(o.ObjectMeta, o.Type, o.keys())
			return b.addObject("Secret", c.Namespace, c.Name, func() { b.s.Secrets = append(b.s.Secrets, c) })
		})
	case group == "policy" && tm.Kind == "PodDisruptionBudget":
		var o policyv1.PodDisruptionBudget
		return decodeInto(doc, &o, func() error {
			p := PodDisruptionBudget(tm.APIVersion, &o)
			return b.addObject("PodDisruptionBudget", p.Namespace, p.Name, func() {
				b.s.PodDisruptionBudgets = append(b.s.PodDisruptionBudgets, p)
			})
		})
	case group == "autoscaling" && tm.Kind == "HorizontalPodAutoscaler":
		h, err := decodeHPA(tm.APIVersion, doc)
		if err != nil {
			return err
		}
		n := HorizontalPodAutoscaler(tm.APIVersion, h)
		return b.addObject("HorizontalPodAutoscaler", n.Namespace, n.Name, func() {
			b.s.HorizontalPodAutoscalers = append(b.s.HorizontalPodAutoscalers, n)
		})
	case group == "networking.k8s.io" && tm.Kind == "Ingress" && tm.APIVersion == "networking.k8s.io/v1":
		var o networkingv1.Ingress
		return decodeInto(doc, &o, func() error {
			i := Ingress(&o)
			return b.addObject("Ingress", i.Namespace, i.Name, func() { b.s.Ingresses = append(b.s.Ingresses, i) })
		})
	case group == "networking.k8s.io" && tm.Kind == "NetworkPolicy":
		var o networkingv1.NetworkPolicy
		return decodeInto(doc, &o, func() error {
			n := NetworkPolicy(&o)
			return b.addObject("NetworkPolicy", n.Namespace, n.Name, func() { b.s.NetworkPolicies = append(b.s.NetworkPolicies, n) })
		})
	case group == "bitnami.com" && tm.Kind == "SealedSecret":
		var o sealedSecret
		return decodeInto(doc, &o, func() error {
			n := o.normalize()
			return b.addObject("SealedSecret", n.Namespace, n.Name, func() { b.s.SealedSecrets = append(b.s.SealedSecrets, n) })
		})
	case group == "configuration.konghq.com" && (tm.Kind == snapshot.KindKongPlugin || tm.Kind == snapshot.KindKongClusterPlugin):
		var o kongPlugin
		return decodeInto(doc, &o, func() error {
			n := o.normalize(tm.Kind)
			return b.addObject(n.Kind, n.Namespace, n.Name, func() { b.s.KongPlugins = append(b.s.KongPlugins, n) })
		})
	default:
		// Every other kind (RBAC, CRDs, custom resources, older API
		// versions) is kept in generic, sanitized form (ADR-0003).
		// Kinds the snapshot does not model were skipped before ADR-0003,
		// so nothing about them may start failing the run: a document
		// that does not decode, has no name (a values.yaml with a kind:
		// key) or repeats an object (one Application per environment
		// folder) is skipped, keeping the first.
		var o genericObject
		if json.Unmarshal(doc, &o) != nil || o.Name == "" || o.Kind == "" {
			return nil
		}
		key := snapshot.ResourceRef{Kind: group + "/" + o.Kind, Namespace: o.Namespace, Name: o.Name}.String()
		if b.seen[key] {
			return nil
		}
		n := o.normalize(group)
		return b.addObject(group+"/"+n.Kind, n.Namespace, n.Name, func() { b.s.Objects = append(b.s.Objects, n) })
	}
}

func decodeInto(doc []byte, into any, then func() error) error {
	if err := json.Unmarshal(doc, into); err != nil {
		return err
	}
	return then()
}

// decodeHPA reads autoscaling/v1 by converting its single CPU target to a
// v2 resource metric; v2 and v2beta2 share the v2 shape.
func decodeHPA(apiVersion string, doc []byte) (*autoscalingv2.HorizontalPodAutoscaler, error) {
	if apiVersion != "autoscaling/v1" {
		var h autoscalingv2.HorizontalPodAutoscaler
		return &h, json.Unmarshal(doc, &h)
	}
	var v1 autoscalingv1.HorizontalPodAutoscaler
	if err := json.Unmarshal(doc, &v1); err != nil {
		return nil, err
	}
	h := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: v1.ObjectMeta}
	h.Spec.ScaleTargetRef = autoscalingv2.CrossVersionObjectReference{
		Kind: v1.Spec.ScaleTargetRef.Kind, Name: v1.Spec.ScaleTargetRef.Name, APIVersion: v1.Spec.ScaleTargetRef.APIVersion,
	}
	h.Spec.MinReplicas, h.Spec.MaxReplicas = v1.Spec.MinReplicas, v1.Spec.MaxReplicas
	if v1.Spec.TargetCPUUtilizationPercentage != nil {
		h.Spec.Metrics = []autoscalingv2.MetricSpec{{
			Type: autoscalingv2.ResourceMetricSourceType,
			Resource: &autoscalingv2.ResourceMetricSource{
				Name:   corev1.ResourceCPU,
				Target: autoscalingv2.MetricTarget{Type: autoscalingv2.UtilizationMetricType, AverageUtilization: v1.Spec.TargetCPUUtilizationPercentage},
			},
		}}
	}
	return h, nil
}

func (b *builder) addWorkload(w snapshot.Workload) error {
	return b.addObject(w.Kind, w.Namespace, w.Name, func() { b.s.Workloads = append(b.s.Workloads, w) })
}

func (b *builder) addObject(kind, namespace, name string, add func()) error {
	if name == "" {
		return errors.New("metadata.name is required")
	}
	key := snapshot.ResourceRef{Kind: kind, Namespace: namespace, Name: name}.String()
	if b.seen[key] {
		return fmt.Errorf("%s is defined more than once", key)
	}
	b.seen[key] = true
	add()
	return nil
}

// spec returns the accumulated spec with every list sorted by identity, so
// the snapshot does not depend on file or document order.
func (b *builder) spec() snapshot.Spec {
	s := b.s
	sort.Slice(s.Namespaces, func(i, j int) bool { return s.Namespaces[i].Name < s.Namespaces[j].Name })
	sort.Slice(s.Workloads, func(i, j int) bool { return s.Workloads[i].Ref().String() < s.Workloads[j].Ref().String() })
	sortMeta(s.Services, func(x snapshot.Service) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.PodDisruptionBudgets, func(x snapshot.PodDisruptionBudget) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.HorizontalPodAutoscalers, func(x snapshot.HorizontalPodAutoscaler) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.ConfigMaps, func(x snapshot.ConfigRef) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.Secrets, func(x snapshot.ConfigRef) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.Ingresses, func(x snapshot.Ingress) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.NetworkPolicies, func(x snapshot.NetworkPolicy) snapshot.ObjectMeta { return x.ObjectMeta })
	sortMeta(s.SealedSecrets, func(x snapshot.SealedSecret) snapshot.ObjectMeta { return x.ObjectMeta })
	sort.SliceStable(s.KongPlugins, func(i, j int) bool {
		return s.KongPlugins[i].Ref().String() < s.KongPlugins[j].Ref().String()
	})
	sort.SliceStable(s.Objects, func(i, j int) bool {
		a, b := s.Objects[i], s.Objects[j]
		if a.APIVersion != b.APIVersion {
			return a.APIVersion < b.APIVersion
		}
		return a.Ref().String() < b.Ref().String()
	})
	return s
}

func sortMeta[T any](xs []T, meta func(T) snapshot.ObjectMeta) {
	sort.Slice(xs, func(i, j int) bool {
		a, b := meta(xs[i]), meta(xs[j])
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
}

// discard decodes any JSON value and keeps nothing, so Secret and
// ConfigMap values are never held as Go strings.
type discard struct{}

func (*discard) UnmarshalJSON([]byte) error { return nil }

// secretKeys decodes a Secret keeping only metadata, type and key names.
type secretKeys struct {
	metav1.ObjectMeta `json:"metadata"`
	Type              string              `json:"type"`
	Data              map[string]*discard `json:"data"`
	StringData        map[string]*discard `json:"stringData"`
}

func (s *secretKeys) keys() []string { return mergeKeys(s.Data, s.StringData) }

// configMapKeys decodes a ConfigMap keeping only metadata and key names.
type configMapKeys struct {
	metav1.ObjectMeta `json:"metadata"`
	Data              map[string]*discard `json:"data"`
	BinaryData        map[string]*discard `json:"binaryData"`
}

func (c *configMapKeys) keys() []string { return mergeKeys(c.Data, c.BinaryData) }

func mergeKeys(ms ...map[string]*discard) []string {
	set := map[string]bool{}
	for _, m := range ms {
		for k := range m {
			set[k] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}
