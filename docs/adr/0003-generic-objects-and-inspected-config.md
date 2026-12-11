# ADR-0003: Generic objects and opt-in config values in the snapshot

- **Status:** Proposed (accepted when merged)
- **Date:** 2026-12-11
- **Issue:** #42. Implemented by #43 (models and generic objects) and #44 (inspected config). Amends [ADR-0002](0002-collector-and-snapshot.md).

## Context

ADR-0002 keeps the snapshot small and value-free: five workload kinds, Services, PDBs, HPAs, and Secrets and ConfigMaps as names and key names. Every other rendered object is skipped. That made the snapshot safe to save and share, and it is now the main limit on what rules can check:

- The gateway and ingress rules (#46, #47, #48) need Ingresses, KongPlugins and SealedSecrets, which the snapshot does not hold at all.
- The APISIX and upstream rules (#51, #52) need a few values that are not secret but do live in ConfigMaps: an `apisix.yaml` route file, `*_SERVICE_URL` entries.
- The cluster checks (#54) need cert-manager and Argo CD status.
- Custom rules (#49) must be able to look at kinds k8s-doctor has never heard of.

Options considered:

1. **Keep every rendered object as it is.** Simplest, and it throws away ADR-0002's guarantee: CRDs and annotations carry credentials more often than one would hope (`last-applied-configuration` holds a whole Secret applied with `kubectl apply`).
2. **Add typed models for each kind a rule needs, nothing else.** Safe, but custom rules (#49) cannot see anything, and each new rule waits for a model.
3. **Typed models for the kinds built-in rules read, and every other object kept in a sanitized generic form; ConfigMap values only when the user names the keys.** This is the choice below.

## Decision

### Typed models

These kinds get Go types in `internal/snapshot`, filled by both collectors through the shared normalization, and checked by the cross-mode test (#9). Only the fields listed are kept.

| Kind (group) | Kept |
|---|---|
| Ingress (`networking.k8s.io`) | name, namespace, labels, annotations; `ingressClassName`; `rules[].host`; `rules[].http.paths[]` path, pathType and backend Service name and port; `tls[].hosts` and `secretName`; `defaultBackend` Service |
| NetworkPolicy (`networking.k8s.io`) | name, namespace, labels; `podSelector`; `policyTypes`; `ingress[]`/`egress[]` peers (`podSelector`, `namespaceSelector`, `ipBlock.cidr` and `except`) and ports |
| SealedSecret (`bitnami.com`) | name, namespace, labels; the scope annotations `sealedsecrets.bitnami.com/cluster-wide` and `namespace-wide`; `spec.template` name, namespace, type and labels; the key names of `encryptedData` |
| KongPlugin, KongClusterPlugin (`configuration.konghq.com`) | name, namespace (KongPlugin), labels; `plugin`; `disabled`; the top-level key names of `config` |
| Certificate (`cert-manager.io`) | name, namespace; `secretName`; `dnsNames`; `issuerRef` name, kind and group |
| Issuer, ClusterIssuer (`cert-manager.io`) | name, namespace (Issuer); the issuer type (`acme`, `ca`, `selfSigned`, `vault`, `venafi`); for ACME, the solver types (`http01`, `dns01`) |
| Application (`argoproj.io`) | name, namespace; `project`; each source's `repoURL` with any user info removed, `path`, `chart`, `targetRevision`; `destination` server or name, and namespace |

HPA keeps the `autoscaling/v2` metrics and `behavior` it has today. In cluster mode, `runtime` gains the status these rules read: Certificate `Ready` condition with reason and message, the reason on the CertificateRequest, Order and Challenge it leads to, and Application sync status, health status and message. Manifest mode has none of these, as before.

### Generic objects

Every other object a build renders, or a cluster collector lists (below), is kept under `spec.objects` as `apiVersion`, `kind`, `metadata` (name, namespace, labels, annotations) and `spec`. Nothing else at the top level is kept, so `data`, `stringData`, `binaryData` and `status` on an unknown kind never enter the snapshot. A typed kind is never also kept as a generic object. Generic objects are for custom rules (#49) and for built-in rules that need a kind before it earns a model.

### Sanitizing rules

These apply to every object, typed or generic, in both modes, before anything is stored. Rules 1 to 3 apply while decoding, so those values are never held as Go strings (as ADR-0002 already does for Secrets); the others need the value read once to decide, and drop it before the object is kept:

1. Secret `data` and `stringData` are never kept. Key names stay, in manifest mode only, as today.
2. SealedSecret `spec.encryptedData` values are never kept, only their key names. `spec.template.data`, which may hold plain values, is never kept. Nothing is ever decrypted.
3. ConfigMap `data` and `binaryData` values are never kept, except inspected keys (below).
4. Environment variable literal values (`env[].value`) are dropped wherever a pod template appears, typed or generic, as today.
5. On every object, the annotation `kubectl.kubernetes.io/last-applied-configuration` and `metadata.managedFields` are dropped.
6. In a generic object's `spec`, any string value whose map key contains, ignoring case and `_`/`-`, one of `apikey`, `token`, `password`, `secret`, `authorization`, `credential` or `privatekey` is replaced with `[REDACTED]`, unless the key ends in `name` (`secretName` names an object, it is not one). This is the key list the LLM layer already redacts on, plus the last two.
7. A few kinds are known to hold credentials in `spec` and are kept as metadata only: `KongCredential` (`configuration.konghq.com`), and any kind listed under `snapshot.metadataOnlyKinds` in the config.
8. A generic object larger than 64 KiB after these rules is kept as metadata only, with a note, so one large CRD cannot bloat the snapshot.

A leak test plants a value in each of these places (Secret data, SealedSecret ciphertext and template data, a ConfigMap key not inspected, an env literal, last-applied-configuration, a `password` field in a CRD, a KongCredential) and checks that none appears in the snapshot JSON, any report format, or an LLM prompt.

### Inspected config

ConfigMap values are kept only for keys the user names:

```yaml
inspect:
  configMapKeys: ["apisix.yaml", "*_SERVICE_URL"]
```

Matching values go into a separate top-level `inspected` section of the snapshot, one entry per ConfigMap key with namespace, ConfigMap name, key and value, and the section is marked sensitive. Rules read values only from there. Reports never print an inspected value whole: at most the key and the first 60 characters. The LLM layer replaces every inspected value with `[INSPECTED]` before a prompt is built. With no `inspect` config, the snapshot holds no ConfigMap value at all, and the existing leak test keeps passing unchanged. `${VAR}` placeholder resolution and its `unresolved: secret` marker are #44's to specify.

### Cluster mode

- The typed CRD kinds are listed through the dynamic client only when their CRD is installed. A missing CRD is not an error; the rules that need it are reported as not run, with the reason.
- The read-only ClusterRole gains `list` on exactly the typed kinds above: `networking.k8s.io` ingresses and networkpolicies, `bitnami.com` sealedsecrets, `configuration.konghq.com` kongplugins and kongclusterplugins, `cert-manager.io` certificates, certificaterequests, issuers and clusterissuers, `acme.cert-manager.io` orders and challenges, `argoproj.io` applications. Still no `watch`, no write verb, and no `get` on Secrets. The RBAC sync test covers the new rows.
- SealedSecrets are listed with the full object (there is no metadata-only way to read key names), so the collector decodes `encryptedData` into a type that discards values, as ADR-0002 does for Secret data.
- Generic objects are not listed in cluster mode by default: that would need `list` on every resource. Kinds named in `cluster.genericKinds` (group, version, resource) are listed, and the user adds the matching RBAC rows; `docs/cli.md` says which.
- Inspected ConfigMaps: the collector issues `get` only on the ConfigMaps named in `inspect.configMaps` (namespace and name). The shipped ClusterRole does not grant `get` on ConfigMaps; `deploy/rbac` gains an example Role with `resourceNames` that the user fills in, so the grant is no wider than the config.

### Schema version

The snapshot moves to `v1alpha2`. The loader still reads `v1alpha1` snapshots and fixtures, with the new sections empty.

## Consequences

- Rules for ingress, gateway, certificate and Argo CD problems can be written against typed fields, and custom rules can read any kind in manifest mode.
- The snapshot is still safe to share as long as the sanitizing rules hold; the leak test is what holds them, so each new typed kind or rule that reads values adds a planted value there.
- The guarantee is weaker than ADR-0002's in one deliberate place: inspected ConfigMap values. They are opt-in by key, kept in one section, truncated in reports and replaced before any LLM call.
- Rule 6 is a heuristic. A credential under an innocent key name in an unknown CRD can still reach the snapshot; rule 7's config list is the escape hatch, and `docs/cli.md` says so.
- The ClusterRole grows by one row per typed CRD group, and the namespaced Role by the namespaced ones. Users who do not run those CRDs see the rules as not run, not as passing.
