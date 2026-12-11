// Package patch drafts manifest fixes for findings (#18) and surfaces one
// only when it passes two gates: the patched object validates against the
// Kubernetes JSON schemas (kubeconform, offline), and re-running the rule
// engine on the patched manifests clears the finding without raising a new
// one. Patches are shown, never applied.
package patch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yannh/kubeconform/pkg/resource"
	"github.com/yannh/kubeconform/pkg/validator"
	"sigs.k8s.io/yaml"

	"github.com/rbalukja15/k8s-doctor/internal/collector"
	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// Actions.
const (
	ActionModify = "modify" // change an existing object
	ActionCreate = "create" // add a new object
)

// Patch is a fix that passed both gates.
type Patch struct {
	FindingID string
	Action    string
	// Resource is the object changed or created.
	Resource snapshot.ResourceRef
	// Diff is a unified diff of the object's YAML; for a new object, from
	// nothing.
	Diff string
	// Note is a caveat to read before applying it, or "".
	Note string
}

// Suppressed is a drafted patch that a gate refused.
type Suppressed struct {
	FindingID string
	Reason    string
	// Setup is true when the schema directory has no schema for the kind,
	// a problem with --schemas rather than with the patch.
	Setup bool
}

// errNoSchema means the schema directory has no schema for a kind.
var errNoSchema = errors.New("no schema for this kind")

// ErrNoSchemas means the schema directory is missing, so gate 1 cannot run
// and no patch may be surfaced.
var ErrNoSchemas = errors.New("kubernetes JSON schemas not found")

// Drafter drafts and gates patches for the findings of one manifest
// snapshot.
type Drafter struct {
	docs      [][]byte
	objs      []map[string]any
	snap      *snapshot.Snapshot
	engine    *rules.Engine
	validator validator.Validator
	baseline  map[string]bool
	// created are the objects earlier patches create, so two patches never
	// create the same one.
	created map[snapshot.ResourceRef]bool
}

// New prepares a drafter over docs (from collector.Documents) and the
// snapshot built from them. schemaDir holds the standalone-strict schemas
// fetched by make schemas.
func New(docs [][]byte, snap *snapshot.Snapshot, engine *rules.Engine, schemaDir string) (*Drafter, error) {
	if snap.Mode != snapshot.ModeManifest {
		return nil, errors.New("patches need manifest mode: there is no manifest to patch in a cluster snapshot")
	}
	if info, err := os.Stat(schemaDir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%w in %s (run make schemas, or pass --schemas)", ErrNoSchemas, schemaDir)
	}
	v, err := validator.New([]string{filepath.ToSlash(schemaDir) + "/{{ .ResourceKind }}{{ .KindSuffix }}.json"},
		validator.Opts{Strict: true})
	if err != nil {
		return nil, err
	}
	d := &Drafter{docs: docs, snap: snap, engine: engine, validator: v, baseline: map[string]bool{}, created: map[snapshot.ResourceRef]bool{}}
	for _, doc := range docs {
		var obj map[string]any
		if err := json.Unmarshal(doc, &obj); err != nil {
			return nil, err
		}
		d.objs = append(d.objs, obj)
	}
	for _, f := range engine.Run(snap).Findings {
		d.baseline[f.ID] = true
	}
	return d, nil
}

// DraftAll drafts a patch for every finding that has a template. It returns
// the patches that passed both gates, keyed by finding ID, and the ones a
// gate suppressed.
func (d *Drafter) DraftAll(findings []rules.Finding) (map[string]Patch, []Suppressed) {
	out := map[string]Patch{}
	var suppressed []Suppressed
	for _, f := range findings {
		p, err := d.Draft(f)
		switch {
		case err == nil:
			out[f.ID] = p
		case errors.Is(err, errNoDraft):
		default:
			suppressed = append(suppressed, Suppressed{FindingID: f.ID, Reason: err.Error(), Setup: errors.Is(err, errNoSchema)})
		}
	}
	return out, suppressed
}

var errNoDraft = errors.New("no patch template applies")

// Draft drafts and gates a patch for one finding. It returns an error
// wrapping errNoDraft when no template applies, and another error when a
// gate refused the draft.
func (d *Drafter) Draft(f rules.Finding) (Patch, error) {
	tmpl, ok := templates[f.RuleID]
	if !ok {
		return Patch{}, errNoDraft
	}
	i := d.find(f.Resource)
	if i < 0 {
		return Patch{}, fmt.Errorf("%w: %s is not in the manifests", errNoDraft, f.Resource)
	}
	obj := deepCopy(d.objs[i])
	e, ok := tmpl(obj, f)
	if !ok {
		return Patch{}, errNoDraft
	}

	p := Patch{FindingID: f.ID, Action: ActionModify, Resource: f.Resource, Note: e.note}
	target, before := obj, d.objs[i]
	docs := slices.Clone(d.docs)
	if e.create != nil {
		p.Action, target, before = ActionCreate, e.create, nil
		p.Resource = refOf(e.create)
		if d.taken(p.Resource) {
			// Another workload of the same name (a Deployment and a
			// StatefulSet web, say) already has, or is getting, this
			// name: add the kind.
			meta, _ := e.create["metadata"].(map[string]any)
			meta["name"] = f.Resource.Name + "-" + strings.ToLower(f.Resource.Kind)
			p.Resource = refOf(e.create)
		}
		if d.taken(p.Resource) {
			return Patch{}, fmt.Errorf("%s already exists", p.Resource)
		}
	}
	doc, err := json.Marshal(target)
	if err != nil {
		return Patch{}, err
	}
	if e.create != nil {
		docs = append(docs, doc)
	} else {
		docs[i] = doc
	}

	if err := d.validate(doc); err != nil {
		return Patch{}, fmt.Errorf("gate 1 (schema): %w", err)
	}
	if err := d.recheck(f, docs); err != nil {
		return Patch{}, fmt.Errorf("gate 2 (re-run): %w", err)
	}

	a, err := toYAML(before)
	if err != nil {
		return Patch{}, err
	}
	b, err := toYAML(target)
	if err != nil {
		return Patch{}, err
	}
	p.Diff = unifiedDiff(fileName(p.Resource), a, b)
	if e.create != nil {
		d.created[p.Resource] = true
	}
	return p, nil
}

// taken reports whether an object ref is in the manifests or created by an
// earlier patch.
func (d *Drafter) taken(ref snapshot.ResourceRef) bool {
	return d.find(ref) >= 0 || d.created[ref]
}

// validate is gate 1: the object must match its schema, strictly.
func (d *Drafter) validate(doc []byte) error {
	res := d.validator.ValidateResource(resource.Resource{Path: "patch", Bytes: doc})
	switch res.Status {
	case validator.Valid:
		return nil
	case validator.Invalid:
		msgs := make([]string, 0, len(res.ValidationErrors))
		for _, e := range res.ValidationErrors {
			msgs = append(msgs, e.Path+": "+e.Msg)
		}
		return errors.New(strings.Join(msgs, "; "))
	case validator.Error:
		if strings.Contains(res.Err.Error(), "could not find schema") {
			return fmt.Errorf("%w: %w", errNoSchema, res.Err)
		}
		return res.Err
	}
	return fmt.Errorf("validation status %d", res.Status)
}

// recheck is gate 2: the finding must be gone, and no finding that was not
// there before may appear.
//
// shortcut: it rebuilds the spec and runs every rule once per patch, so the
// cost is findings times objects. That is instant for a folder of tens of
// objects; for hundreds, run the rules on the changed object only.
func (d *Drafter) recheck(f rules.Finding, docs [][]byte) error {
	spec, err := collector.Spec(docs)
	if err != nil {
		return err
	}
	patched := *d.snap
	patched.Spec = spec
	for _, g := range d.engine.Run(&patched).Findings {
		if g.ID == f.ID {
			return errors.New("the finding is still reported")
		}
		if !d.baseline[g.ID] {
			return fmt.Errorf("it raises a new finding: %s on %s at %s", g.RuleID, g.Resource, g.FieldPath)
		}
	}
	return nil
}

// find returns the index of the object ref names, or -1.
func (d *Drafter) find(ref snapshot.ResourceRef) int {
	for i, obj := range d.objs {
		if refOf(obj) == ref {
			return i
		}
	}
	return -1
}

func refOf(obj map[string]any) snapshot.ResourceRef {
	kind, _ := obj["kind"].(string)
	meta, _ := obj["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	ns, _ := meta["namespace"].(string)
	if ns == "" && !clusterScoped[kind] {
		ns = collector.DefaultNamespace
	}
	return snapshot.ResourceRef{Kind: kind, Namespace: ns, Name: name}
}

// clusterScoped are the cluster-scoped kinds the snapshot models.
var clusterScoped = map[string]bool{"Namespace": true}

func deepCopy(obj map[string]any) map[string]any {
	data, _ := json.Marshal(obj)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return out
}

func toYAML(obj map[string]any) (string, error) {
	if obj == nil {
		return "", nil
	}
	data, err := yaml.Marshal(obj)
	return string(data), err
}

func fileName(ref snapshot.ResourceRef) string {
	parts := []string{strings.ToLower(ref.Kind)}
	if ref.Namespace != "" {
		parts = append(parts, ref.Namespace)
	}
	return strings.Join(append(parts, ref.Name), "/") + ".yaml"
}
