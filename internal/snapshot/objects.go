package snapshot

import "encoding/json"

// The kinds below are modelled as ADR-0003 decides. Only the fields listed
// there are kept.

// Ingress is a networking.k8s.io/v1 Ingress.
type Ingress struct {
	ObjectMeta
	Annotations      map[string]string `json:"annotations,omitempty"`
	IngressClassName string            `json:"ingressClassName,omitempty"`
	Rules            []IngressRule     `json:"rules,omitempty"`
	TLS              []IngressTLS      `json:"tls,omitempty"`
	DefaultBackend   *IngressBackend   `json:"defaultBackend,omitempty"`
}

// Ref returns the Ingress's resource reference.
func (i *Ingress) Ref() ResourceRef {
	return ResourceRef{Kind: "Ingress", Namespace: i.Namespace, Name: i.Name}
}

// IngressRule is one host rule. Host is empty for a rule that matches every
// host.
type IngressRule struct {
	Host  string        `json:"host,omitempty"`
	Paths []IngressPath `json:"paths,omitempty"`
}

// IngressPath is one HTTP path and the Service it routes to.
type IngressPath struct {
	Path     string         `json:"path,omitempty"`
	PathType string         `json:"pathType,omitempty"`
	Backend  IngressBackend `json:"backend"`
}

// IngressBackend is a Service backend. Port is the port number or name as
// written. A resource backend has neither and is kept empty.
type IngressBackend struct {
	Service string `json:"service,omitempty"`
	Port    string `json:"port,omitempty"`
}

// IngressTLS is one TLS entry.
type IngressTLS struct {
	Hosts      []string `json:"hosts,omitempty"`
	SecretName string   `json:"secretName,omitempty"`
}

// LabelSelector is a label selector as written. A nil *LabelSelector is an
// absent selector; a non-nil empty one selects everything.
type LabelSelector struct {
	MatchLabels      map[string]string          `json:"matchLabels,omitempty"`
	MatchExpressions []LabelSelectorRequirement `json:"matchExpressions,omitempty"`
}

// LabelSelectorRequirement is one matchExpressions entry.
type LabelSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

// NetworkPolicy is a networking.k8s.io/v1 NetworkPolicy.
type NetworkPolicy struct {
	ObjectMeta
	PodSelector LabelSelector       `json:"podSelector"`
	PolicyTypes []string            `json:"policyTypes,omitempty"`
	Ingress     []NetworkPolicyRule `json:"ingress,omitempty"`
	Egress      []NetworkPolicyRule `json:"egress,omitempty"`
}

// NetworkPolicyRule is one ingress or egress rule: its from or to peers and
// its ports.
type NetworkPolicyRule struct {
	Peers []NetworkPolicyPeer `json:"peers,omitempty"`
	Ports []NetworkPolicyPort `json:"ports,omitempty"`
}

// NetworkPolicyPeer is one peer.
type NetworkPolicyPeer struct {
	PodSelector       *LabelSelector `json:"podSelector,omitempty"`
	NamespaceSelector *LabelSelector `json:"namespaceSelector,omitempty"`
	IPBlock           *IPBlock       `json:"ipBlock,omitempty"`
}

// IPBlock is a CIDR with exceptions.
type IPBlock struct {
	CIDR   string   `json:"cidr"`
	Except []string `json:"except,omitempty"`
}

// NetworkPolicyPort is one port. Port is the number or name as written.
type NetworkPolicyPort struct {
	Protocol string `json:"protocol,omitempty"`
	Port     string `json:"port,omitempty"`
	EndPort  *int32 `json:"endPort,omitempty"`
}

// SealedSecret scopes, from the sealedsecrets.bitnami.com annotations.
const (
	SealedScopeStrict        = "strict"
	SealedScopeNamespaceWide = "namespace-wide"
	SealedScopeClusterWide   = "cluster-wide"
)

// SealedSecret is a bitnami.com SealedSecret. Its ciphertext and any plain
// template data are never kept, only key names.
type SealedSecret struct {
	ObjectMeta
	// Scope is strict, namespace-wide or cluster-wide.
	Scope    string               `json:"scope"`
	Template SealedSecretTemplate `json:"template"`
	// Keys are the key names of spec.encryptedData.
	Keys []string `json:"keys,omitempty"`
}

// Ref returns the SealedSecret's resource reference.
func (s *SealedSecret) Ref() ResourceRef {
	return ResourceRef{Kind: "SealedSecret", Namespace: s.Namespace, Name: s.Name}
}

// SecretName is the name of the Secret the controller creates: the
// template's name when it sets one, otherwise the SealedSecret's.
func (s *SealedSecret) SecretName() string {
	if s.Template.Name != "" {
		return s.Template.Name
	}
	return s.Name
}

// SealedSecretTemplate is the metadata and type of the Secret to create.
type SealedSecretTemplate struct {
	Name      string            `json:"name,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Type      string            `json:"type,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

// Kong plugin kinds.
const (
	KindKongPlugin        = "KongPlugin"
	KindKongClusterPlugin = "KongClusterPlugin"
)

// KongPlugin is a configuration.konghq.com KongPlugin or KongClusterPlugin
// (Kind says which; a KongClusterPlugin has no namespace). Only the key
// names of its config are kept.
type KongPlugin struct {
	Kind string `json:"kind"`
	ObjectMeta
	Plugin     string   `json:"plugin"`
	Disabled   bool     `json:"disabled,omitempty"`
	ConfigKeys []string `json:"configKeys,omitempty"`
}

// Ref returns the plugin's resource reference.
func (k *KongPlugin) Ref() ResourceRef {
	return ResourceRef{Kind: k.Kind, Namespace: k.Namespace, Name: k.Name}
}

// Object is any other rendered object, sanitized as ADR-0003 says: only
// apiVersion, kind, metadata and spec, with credentials redacted. Note
// says why the spec was left out, when it was.
type Object struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	ObjectMeta
	Annotations map[string]string `json:"annotations,omitempty"`
	Spec        json.RawMessage   `json:"spec,omitempty"`
	Note        string            `json:"note,omitempty"`
}

// Ref returns the object's resource reference.
func (o *Object) Ref() ResourceRef {
	return ResourceRef{Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}
}
