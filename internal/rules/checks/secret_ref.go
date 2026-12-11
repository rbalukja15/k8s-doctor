package checks

import (
	"fmt"
	"path"
	"strconv"

	"github.com/rbalukja15/k8s-doctor/internal/rules"
	"github.com/rbalukja15/k8s-doctor/internal/snapshot"
)

// secretRefParams are the params of secret-ref-missing.
type secretRefParams struct {
	RuntimeSecrets []string `json:"runtimeSecrets" doc:"name patterns of Secrets created at runtime (by an operator, a CSI driver, by hand), which are never in the output"`
}

// secretRefMissing flags a reference to a Secret that the output neither
// contains nor provides through a SealedSecret: the pod or Ingress fails
// only at rollout time.
type secretRefMissing struct {
	meta
	runtime []string
}

func newSecretRefMissing() rules.Rule {
	return secretRefMissing{meta: meta{
		id:       "secret-ref-missing",
		category: CategoryHygiene,
		severity: rules.SeverityHigh,
		modes:    []snapshot.Mode{snapshot.ModeManifest},
		description: "A workload (env secretKeyRef, envFrom secretRef, secret or projected volume, imagePullSecrets) or an " +
			"Ingress tls entry names a Secret that is neither a Secret nor a SealedSecret's Secret in the same namespace of " +
			"the output, and does not match rules.secret-ref-missing.params.runtimeSecrets. Optional references are skipped, " +
			"and the TLS secrets of an Ingress with a cert-manager issuer annotation count as present, wherever they are used, since cert-manager creates them. " +
			"Manifest mode only: a cluster snapshot may leave Secrets out.",
	}}
}

func (r secretRefMissing) Params() any { return &secretRefParams{} }

func (r secretRefMissing) WithParams(p any) (rules.Rule, error) {
	if p == nil {
		return r, nil
	}
	for i, pat := range p.(*secretRefParams).RuntimeSecrets {
		if _, err := path.Match(pat, ""); err != nil {
			return nil, fmt.Errorf("params: runtimeSecrets[%d]: bad pattern %q", i, pat)
		}
	}
	r.runtime = p.(*secretRefParams).RuntimeSecrets
	return r, nil
}

func (r secretRefMissing) ParamsExample() string {
	return "runtimeSecrets:\n  - \"*-tls\"\n  - registry-credentials\n"
}

func (r secretRefMissing) atRuntime(name string) bool {
	for _, pat := range r.runtime {
		if ok, _ := path.Match(pat, name); ok {
			return true
		}
	}
	return false
}

func (r secretRefMissing) Evaluate(s *snapshot.Snapshot) []rules.Finding {
	present := map[string]bool{}
	for i := range s.Spec.Secrets {
		present[s.Spec.Secrets[i].Namespace+"/"+s.Spec.Secrets[i].Name] = true
	}
	for i := range s.Spec.SealedSecrets {
		ss := &s.Spec.SealedSecrets[i]
		present[ss.Namespace+"/"+ss.SecretName()] = true
	}
	// cert-manager creates the TLS secret of an Ingress with an issuer
	// annotation, so a workload mounting it is fine too.
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		if certManaged(ing) {
			for _, t := range ing.TLS {
				present[ing.Namespace+"/"+t.SecretName] = true
			}
		}
	}
	var out []rules.Finding
	check := func(ref snapshot.ResourceRef, field, name string, optional bool, via string) {
		if name == "" || optional || present[ref.Namespace+"/"+name] || r.atRuntime(name) {
			return
		}
		out = append(out, rules.Finding{
			Resource:  ref,
			FieldPath: field,
			Message:   ref.Kind + " " + ref.Name + " uses Secret " + name + " (" + via + "), which is not in the output",
			Evidence:  map[string]string{"secret": name, "via": via},
		})
	}
	for i := range s.Spec.Workloads {
		w := &s.Spec.Workloads[i]
		spec := &w.Template.Spec
		podPath := w.PodSpecPath()
		for _, v := range spec.Volumes {
			vpath := podPath + ".volumes[name=" + v.Name + "]"
			if v.Type == "secret" {
				check(w.Ref(), vpath+".secret.secretName", v.Source, v.Optional, "volume "+v.Name)
			}
			for _, ps := range v.ProjectedSecrets {
				check(w.Ref(), vpath+".projected.sources[secret.name="+ps.Name+"]", ps.Name, ps.Optional, "projected volume "+v.Name)
			}
		}
		for _, name := range spec.ImagePullSecrets {
			check(w.Ref(), podPath+".imagePullSecrets[name="+name+"]", name, false, "imagePullSecrets")
		}
	}
	eachPodContainer(s, func(w *snapshot.Workload, c *snapshot.Container, cpath string) {
		for _, e := range c.Env {
			if e.SourceType == "secretKeyRef" {
				check(w.Ref(), cpath+".env[name="+e.Name+"].valueFrom.secretKeyRef.name", e.Ref, e.Optional, "env "+e.Name+" in container "+c.Name)
			}
		}
		for j, e := range c.EnvFrom {
			if e.SourceType == "secretRef" {
				check(w.Ref(), cpath+".envFrom["+strconv.Itoa(j)+"].secretRef.name", e.Ref, e.Optional, "envFrom in container "+c.Name)
			}
		}
	})
	for i := range s.Spec.Ingresses {
		ing := &s.Spec.Ingresses[i]
		if certManaged(ing) {
			continue
		}
		for _, t := range ing.TLS {
			check(ing.Ref(), "spec.tls[secretName="+t.SecretName+"].secretName", t.SecretName, false, "tls")
		}
	}
	return out
}

// certManaged reports whether cert-manager issues the Ingress's TLS
// secrets: it has an issuer annotation.
func certManaged(ing *snapshot.Ingress) bool {
	return ing.Annotations[annotationClusterIssuer] != "" || ing.Annotations[annotationIssuer] != ""
}
