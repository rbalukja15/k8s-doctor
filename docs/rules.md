# Rules

Run `k8s-doctor rules` for the list built into your binary.

| ID | Category | Default severity | Modes | Flags |
|---|---|---|---|---|
| `resources-requests-missing` | resources | medium | manifest, cluster | A container with no CPU or memory request. A limit counts as a request, since Kubernetes copies it. |
| `resources-memory-limit-missing` | resources | medium | manifest, cluster | A container with no memory limit. CPU limits are not required. |
| `probe-readiness-missing` | probes | medium | manifest, cluster | A Deployment, StatefulSet or DaemonSet container with no readiness probe. Jobs and CronJobs are skipped. |
| `probe-liveness-missing` | probes | low | manifest, cluster | Same scope, no liveness probe. |
| `image-tag-mutable` | images | medium | manifest, cluster | An image with `:latest` or no tag, unless pinned by digest. A registry port is not mistaken for a tag. |
| `image-pull-policy-stale` | images | high | manifest, cluster | A mutable image with an explicit `IfNotPresent` or `Never` pull policy. |
| `deployment-single-replica` | availability | medium | manifest, cluster | A Deployment with one replica (explicit or defaulted), unless an HPA keeps `minReplicas >= 2`. Scaled-to-zero Deployments and StatefulSets are skipped. |
| `pdb-missing` | availability | medium | manifest, cluster | A Deployment or StatefulSet running at least 2 replicas (or held there by an HPA's `minReplicas`) that no PodDisruptionBudget in its namespace selects. A PDB with an empty selector covers every pod in the namespace. |
| `pdb-blocks-drain` | availability | high | manifest, cluster | A PDB with `maxUnavailable: 0`, `minAvailable: 100%`, or an integer `minAvailable` at or above the fewest replicas of every workload it selects. Workloads scaled to zero are ignored. |
| `security-run-as-root` | security | medium | manifest, cluster | A container (init containers included) that may run as UID 0: no `runAsNonRoot: true` and no non-zero `runAsUser` on the container or the pod. Container fields override pod fields. |
| `security-privileged` | security | critical | manifest, cluster | A container with `privileged: true`. |
| `security-privilege-escalation` | security | medium | manifest, cluster | A container that does not set `allowPrivilegeEscalation: false`. Privileged containers are left to `security-privileged`. |
| `security-root-filesystem-writable` | security | low | manifest, cluster | A container without `readOnlyRootFilesystem: true`. |
| `security-host-path` | security | high | manifest, cluster | A `hostPath` volume. |
| `security-host-namespace` | security | high | manifest, cluster | A pod with `hostNetwork`, `hostPID` or `hostIPC` set to true, one finding per field. |
| `namespace-default` | hygiene | low | manifest, cluster | A workload in the `default` namespace, including manifests with no namespace that no overlay sets. |
| `pod-crashlooping` | availability | high | cluster | A container in `CrashLoopBackOff`, or not ready with 5 or more restarts. A ready container is not judged by its restart count, which never resets. Pods are grouped by owning workload and container, so two crashing replicas give one finding; evidence lists the first 5 pod names and the full count. |
| `container-oomkilled` | resources | high | cluster | A container whose current or last termination was `OOMKilled`. Points at its memory limit. The last termination is kept until the container exits again, so `lastOOMKilledAt` in the evidence says how old the kill is. |
| `spread-missing` | availability | low | manifest, cluster | A Deployment or StatefulSet running at least 2 replicas with no `topologySpreadConstraints` and no pod anti-affinity. Low, because the scheduler's default spreading already applies. |
| `hpa-missing-requests` | resources | high | manifest, cluster | An HPA that scales on CPU or memory utilization while a container of its target has no request for that resource, so the HPA cannot compute utilization. A limit counts as a request. Every HPA on a target is checked. LimitRange default requests are not seen. |
| `api-version-removed` | hygiene | high | manifest | A manifest written against an API version Kubernetes has removed (for example `extensions/v1beta1` Deployments, `policy/v1beta1` PDBs, `autoscaling/v2beta2` HPAs), from a static table. Cluster mode is skipped: the API server answers at whatever version is asked for. |
| `ingress-issuer-mismatch` | ingress | high | manifest | An Ingress on a class listed in `params.issuerByClass` whose `cert-manager.io/cluster-issuer` (or `issuer`) annotation names a different issuer, or that has TLS and no issuer annotation. Classes not in the map are not judged. Needs params. |
| `kong-plugin-missing` | ingress | high | manifest | An Ingress whose `konghq.com/plugins` annotation names a plugin that is neither a KongPlugin in its namespace nor a KongClusterPlugin in the output. One finding per Ingress, listing every missing name. |
| `ingress-internal-host-unrestricted` | ingress | high | manifest | An Ingress with a host matching `params.internalHosts` (Go `path.Match` syntax: `*` spans dots, `?` and `[a-z]` are special too; case is ignored) whose `konghq.com/plugins` names no enabled KongPlugin (same namespace) or KongClusterPlugin of type `ip-restriction`. A plugin with an allowlist-like name but another type does not count. Plugins set on the backing Service are not seen, so a host restricted only there is reported. Needs params. |
| `ingress-tls-host-uncovered` | ingress | medium | manifest | A `rules[].host` that no `tls[].hosts` entry of the same Ingress covers. A wildcard (`*.example.com`) covers exactly one label, and a `tls` entry with no `hosts` covers every host. Ingresses with no `tls` section are plain HTTP and not checked. One finding per host. |
| `ingress-tls-secret-shared` | ingress | low | manifest | One `secretName` in a namespace covering more distinct hosts than `params.maxHosts` (default 1), across every Ingress that uses it. Reported once, on the first of those Ingresses, with the hosts and Ingresses as evidence. |
| `secret-ref-missing` | hygiene | high | manifest | A Secret named by an env `secretKeyRef`, an `envFrom` `secretRef`, a secret or projected volume, `imagePullSecrets` or an Ingress `tls[].secretName` that is neither a Secret nor a SealedSecret's Secret (its template name, else its own name) in the same namespace of the output. Optional references are skipped. TLS secrets of an Ingress with a cert-manager issuer annotation count as present, wherever they are used. Names created at runtime go in `params.runtimeSecrets` (glob patterns). Manifest mode only, since a cluster snapshot may leave Secrets out. |
| `apisix-mutation-route-unscoped` | gateway | high | manifest | An APISIX route, read from an inspected `apisix.yaml` ConfigMap key, that accepts POST, PUT, PATCH or DELETE (explicitly, or by listing no methods) and uses `params.authzPlugin`, while no permission in the plugin's `permissions` names a scope for that method: `orders#GET` alone lets readers write. A permission without a scope covers every method. Plugins from `plugin_config_id` count; plugins from `service_id` are not followed, and a plugin with no permissions list (`lazy_load_paths`) is not judged. If no inspected key matches `configKeys`, the rule checks nothing, so list the key in `inspect.configMapKeys`. An `apisix.yaml` that does not parse is a finding on its ConfigMap. Needs params, and the key in `inspect.configMapKeys`. |
| `upstream-service-missing` | gateway | high | manifest | A gateway upstream, from an inspected `*_URL` value or an APISIX upstream node, whose host names a Service that is not in the output: a short name (the config's namespace), `svc.ns` when `ns` is a namespace in the output, or `svc.ns.svc[.cluster.local]`. Placeholders are filled from the inspected section first. |
| `upstream-unverified` | gateway | low | manifest | A gateway upstream the output cannot confirm: an external host, or an address with a placeholder filled from a Secret (never read) or from an unknown source. An inventory to check by hand, so low; disable it if it is noise. |
| `gateway-internal-https` | gateway | medium | manifest | An `https://` upstream whose host `params.inClusterHosts` maps to an in-cluster Service: the call leaves and re-enters the cluster, and gateway images often do not trust public CAs. Suggests `http://svc.ns`. Needs params. |

## Configuring rules

Put a `.k8s-doctor.yaml` in the working directory, or pass `--config`:

```yaml
rules:
  probe-liveness-missing:
    enabled: false
  image-tag-mutable:
    severity: high
```

Severity overrides do not change finding IDs.

Some rules need values only you know, such as which hosts are internal or which issuer goes with which ingress class. They take them under `params`:

```yaml
rules:
  some-rule-id:
    params:
      patterns:
        - "*.internal.example.com"
```

`k8s-doctor rules` marks the rules that take params and prints each one's fields with an example. Params are checked when the config loads: a misspelled key or a wrong type is an error that names the rule and the key, and `params` on a rule that takes none is an error too. A rule that needs params and has none is listed once under "not run" with the reason, and does not run. A disabled rule's params are not checked, so `enabled: false` always gets past them. Keys are matched the way Go's `encoding/json` matches them, which ignores case. `ingress-issuer-mismatch` takes params:

```yaml
rules:
  ingress-issuer-mismatch:
    params:
      issuerByClass:
        kong: letsencrypt-kong
        nginx: letsencrypt-nginx
```

`ingress-internal-host-unrestricted` needs a list of host patterns, and `ingress-tls-secret-shared` takes an optional limit:

```yaml
rules:
  ingress-internal-host-unrestricted:
    params:
      internalHosts: ["*.internal.example.com", admin.example.com]
  ingress-tls-secret-shared:
    params:
      maxHosts: 3
```

`secret-ref-missing` runs without params; names created at runtime can be allowed:

```yaml
rules:
  secret-ref-missing:
    params:
      runtimeSecrets: ["*-tls", registry-credentials]
```

`apisix-mutation-route-unscoped` reads `apisix.yaml` from inspected ConfigMap values, so the key has to be inspected as well ([cli.md](cli.md#inspected-config-values)):

```yaml
inspect:
  configMapKeys: [apisix.yaml]
rules:
  apisix-mutation-route-unscoped:
    params:
      authzPlugin: authz-keycloak     # required
      permissionsField: permissions   # default
      scopeSeparator: "#"             # default
      configKeys: [apisix.yaml]       # default
```

The upstream rules read the same inspected values. `urlKeys` (default `[*_URL]`) and `apisixKeys` (default `[apisix.yaml]`) choose the keys, on any of the three rules; `gateway-internal-https` also needs its host map:

```yaml
inspect:
  configMapKeys: ["*_URL", apisix.yaml]
rules:
  gateway-internal-https:
    params:
      inClusterHosts:
        - {host: auth.example.com, service: keycloak.auth}
```

The ingress rules run in manifest mode only for now; the cluster collector does not list Ingresses or Kong plugins yet (#43).

Overlay drift is configured in the same file, under `drift`; see [drift.md](drift.md). How `check --root` builds targets is under `kustomize`; see [cli.md](cli.md#targets).
