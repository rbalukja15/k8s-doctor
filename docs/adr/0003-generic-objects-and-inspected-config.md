# ADR-0003: Generic objects and opt-in config values in the snapshot

- **Status:** Accepted (by merging this ADR)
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

Every other object a build renders, or a cluster collector lists (below), is kept under `spec.objects` as `apiVersion`, `kind`, `metadata` (name, namespace, labels, annotations) and `spec`. Nothing else at the top level is kept, so `data`, `stringData`, `binaryData` and `status` on an unknown kind never enter the snapshot. A typed kind is never also kept as a generic object. An unmodeled document that does not decode, has no name, or repeats an object already seen is skipped (the first is kept), since these kinds were skipped entirely before and must not start failing a run. Generic objects are for custom rules (#49) and for built-in rules that need a kind before it earns a model.

### Sanitizing rules

These apply to every object, typed or generic, in both modes, before anything is stored. Rules 1 to 3 apply while decoding, so those values are never held as Go strings (as ADR-0002 already does for Secrets). The one exception is an inspected ConfigMap key (below), which has to be read as a value: for ConfigMaps with inspected keys, rule 3 is applied after decoding, to every other key. The other rules need the value read once to decide, and drop it before the object is kept:

1. Secret `data` and `stringData` are never kept. Key names stay, in manifest mode only, as today.
2. SealedSecret `spec.encryptedData` values are never kept, only their key names. `spec.template.data`, which may hold plain values, is never kept. Nothing is ever decrypted.
3. ConfigMap `data` and `binaryData` values are never kept, except inspected keys (below).
4. Environment variable literal values are dropped wherever they appear, typed or generic. In a generic spec that means: under an env-like key (an explicit list: `env`, `extraEnv`, `envVars`, `environment` and close variants) or a `parameters` key (Helm parameters), a list entry with both `name` and `value` loses `value`, and a map keeps its keys with `[REDACTED]` values. `{name, value}` lists elsewhere are kept: HTTPRoute header and query matches have that shape and are routing data the gateway rules read.
5. On every object, the annotation `kubectl.kubernetes.io/last-applied-configuration` and `metadata.managedFields` are dropped. Other annotation values are redacted when the part of the key after its `/` matches rule 6, and scrubbed as in rule 9.
6. In a generic object's `spec`, the value of any map key that contains, ignoring case and `_`/`-`, one of `apikey`, `token`, `password`, `passwd`, `secret`, `authorization`, `bearer`, `credential`, `accesskey`, `privatekey`, `signingkey`, `sshkey`, `passphrase`, `psk`, `dsn` or `connectionstring`, or that is exactly `auth` or `basicauth`, is replaced with `[REDACTED]`, whatever its type (a string, a list, a map), without looking inside it. A key that ends in `name` is kept when its value is a plain string (`secretName` names an object, it is not one); with any other value it is redacted like the rest. This is the key list the LLM layer already redacts on, plus the others listed here. Short fragments such as `pass` or `auth` inside longer keys are left out on purpose: they match `passthrough`, `bypass` or `oauthIssuerURL`. Helm `values` and `valuesObject` blobs under a `helm` key are redacted whole.
7. A few kinds are known to hold credentials in `spec` and are kept as metadata only: `KongCredential` (`configuration.konghq.com`), and any kind listed under `snapshot.metadataOnlyKinds` in the config.
8. A generic object larger than 64 KiB after these rules is kept as metadata only, with a note, so one large CRD cannot bloat the snapshot.
9. Every kept string that holds a URL loses its userinfo (`https://user:pass@host` becomes `https://[REDACTED]@host`) and the values of query parameters whose names match rule 6 (`?token=x`). This covers Argo CD `repoURL`s and webhook URLs in specs and annotations.
10. Status text kept in cluster mode (Certificate, CertificateRequest, Order, Challenge and Application messages, below) is free text written by other controllers and often quotes URLs and server responses. It is scrubbed as in rule 9 and cut to 512 characters before it is stored.

A leak test plants a value in each of these places (Secret data, SealedSecret ciphertext and template data, a ConfigMap key not inspected, an env literal under `env` and under other names, last-applied-configuration, a `password` field in a CRD as a string, a list and a map, Helm values and parameters, URL userinfo and query tokens in a spec and an annotation, a KongCredential, and in cluster mode a status message) and checks that none appears in the snapshot JSON, any report format, or an LLM prompt.

### Inspected config

ConfigMap values are kept only for keys the user names:

```yaml
inspect:
  configMapKeys: ["apisix.yaml", "*_SERVICE_URL"]   # both modes: which keys keep their values
  configMaps:                                        # cluster mode only: which ConfigMaps to read
    - {namespace: gateway, name: apisix-config}
```

In manifest mode every rendered ConfigMap is already in hand, so `configMapKeys` applies to all of them and `configMaps` is ignored. In cluster mode values can only come from the ConfigMaps listed in `configMaps`; a key pattern that would match in an unlisted ConfigMap matches nothing there, and the run says so once. The cross-mode test lists the same ConfigMaps in both modes.

Matching values go into a separate top-level `inspected` section of the snapshot, one entry per ConfigMap key with namespace, ConfigMap name, key and value, and the section is marked sensitive. Inspected values are scrubbed as in rule 9 before they are stored, and the `snapshot` command, which prints a snapshot for saving, never reads the `inspect` config, so its output holds no inspected value. Rules read values only from there, and a finding's message and evidence may name an inspected key but never quote any part of its value; the leak test plants a credential in an inspected key and checks the report and prompt for every substring of it longer than 8 characters. Reports never print an inspected value whole: at most the key and the first 60 characters. The LLM layer replaces every inspected value with `[INSPECTED]` before a prompt is built. With no `inspect` config, the snapshot holds no ConfigMap value at all, and the existing leak test keeps passing unchanged. `${VAR}` placeholders in an inspected value are resolved against the containers that use its ConfigMap (or, when none does, every container in its namespace): an env `configMapKeyRef` or an `envFrom` ConfigMap gives the value when that key is itself inspected (otherwise `unresolved: not-inspected`, with the source but no value), an env `secretKeyRef` or an `envFrom` Secret or SealedSecret with that key gives `unresolved: secret`, and anything else, a literal env value included (those are dropped on read), gives `unresolved: unknown`.

### Cluster mode

- The typed CRD kinds are listed only when their CRD is installed, which the collector learns from API discovery (no RBAC needed; it does not list CustomResourceDefinitions). They are listed through the REST client as raw JSON and decoded straight into the typed models, not through the dynamic client: `unstructured` objects would hold every value as a string, which rules 1 to 3 forbid. A missing CRD is not an error; the rules that need it are reported as not run, with the reason.
- The read-only ClusterRole gains `list` on exactly the typed kinds above: `networking.k8s.io` ingresses and networkpolicies, `bitnami.com` sealedsecrets, `configuration.konghq.com` kongplugins and kongclusterplugins, `cert-manager.io` certificates, certificaterequests, issuers and clusterissuers, `acme.cert-manager.io` orders and challenges, `argoproj.io` applications. Still no `watch`, no write verb, and no `get` on Secrets. The RBAC sync test covers the new rows.
- SealedSecrets are listed with the full object (there is no metadata-only way to read key names), so the collector decodes `encryptedData` and `spec.template.data` from the raw list response into types that discard values, as ADR-0002 does for Secret data.
- Generic objects are not listed in cluster mode by default: that would need `list` on every resource. Kinds named in `cluster.genericKinds` (group, version, resource) are listed, and the user adds the matching RBAC rows; `docs/cli.md` says which (#43). Their specs are decoded from raw JSON and sanitized before the object is stored; for these kinds, unlike rules 1 to 3, values are briefly held as strings, as in manifest mode.
- Inspected ConfigMaps: the collector issues `get` only on the ConfigMaps named in `inspect.configMaps` (namespace and name), through the full typed client. This is the one read that is not metadata-only; every other ConfigMap is still listed with the metadata client of ADR-0002. The shipped ClusterRole does not grant `get` on ConfigMaps; `deploy/rbac` gains an example Role with `resourceNames` that the user fills in, so the grant is no wider than the config (#44).

### Schema version

The snapshot moves to `v1alpha2`. The loader still reads `v1alpha1` snapshots and fixtures, with the new sections empty.

## Consequences

- Rules for ingress, gateway, certificate and Argo CD problems can be written against typed fields, and custom rules can read any kind in manifest mode.
- The snapshot is still safe to share as long as the sanitizing rules hold; the leak test is what holds them, so each new typed kind or rule that reads values adds a planted value there.
- The guarantee is weaker than ADR-0002's in one deliberate place: inspected ConfigMap values. They are opt-in by key, kept in one section, truncated in reports and replaced before any LLM call.
- Rule 6 is a heuristic. A credential under an innocent key name in an unknown CRD can still reach the snapshot; rule 7's config list is the escape hatch, and `docs/cli.md` says so (#43).
- The ClusterRole grows by one row per typed CRD group, and the namespaced Role by the namespaced ones. Users who do not run those CRDs see the rules as not run, not as passing.
