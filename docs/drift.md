# Overlay drift

Drift compares two kustomize overlays of the same application and reports what differs beyond what is expected. It works for two environments (`overlays/staging` vs a prod tenant) and for two tenants in one environment (`tenant/acme` vs `tenant/globex`). Run it with `k8s-doctor drift --base <overlay> --target <overlay>` ([cli.md](cli.md#drift)).

## Matching

Objects are paired on their kind plus the name they have in their source file. The manifest collector records that name as `source.overlay.origins` in the snapshot, working back from the built name with the `namePrefix` and `nameSuffix` of every kustomization the overlay includes and the generator hashes on ConfigMaps and Secrets. The overlay's own Namespace object matches whatever it is called.

The source name is worked out from the names kustomize built, since kustomize does not keep the origin, so an object whose real name starts with a prefix used elsewhere in the tree (an unprefixed `acme-config` next to `namePrefix: acme-`) is matched as `config`.

An object in one overlay only is a `drift-resource-missing` finding (medium) on the overlay that has it, so an object the target lacks points at the base object; `evidence.onlyIn` names that overlay. All other findings point at the target.

## Field differences

Matched objects are compared field by field. Paths follow the manifest layout down to the field the snapshot records, for example `spec.template.spec.containers[name=api].securityContext.runAsNonRoot`. List items with a name are addressed by name, and lists of plain strings (capabilities, topology keys) are compared as sets, so reordering is not drift. A repeated item name falls back to the item's position. ConfigMap and Secret keys are compared by name only (`data.LOG_LEVEL`); values are never collected.

Before comparing, values are normalized:
- **Object names:** a reference to a renamed object (an HPA's `scaleTargetRef.name`, a ConfigMap or Secret volume's source) goes back to its source name, looked up by kind and name.
- **Namespace:** a value that is exactly the overlay's namespace becomes `{namespace}`.
- **Overlay name:** with the `hostnames` preset, the overlay's name becomes `{overlay}` where it is a whole part of a DNS label inside a hostname, so `acme.shop.example.com` and `api-acme.shop.example.com` normalize. A bare `staging`, or `staging` in a URL path or image repository, is a real value and still shows as drift. The overlay name is its folder name, so when both overlays have the same folder name (`envs/staging/app` and `envs/prod/app`) there is no name to tell them apart: they are labeled by path and the `hostnames` preset is skipped, so hostnames that differ by environment show as drift. Allowlist them, or name the overlay folders after the environment or tenant.

Findings print both values. The snapshot holds no env values or annotations, so a literal credential cannot reach a finding today; when env values arrive (#44), values of secret-looking names will be masked.

Each remaining difference is a `drift-field` finding on the target object, with both values as evidence (`(unset)` when one side lacks the field):

| Severity | Applies to |
|---|---|
| high | security settings (`securityContext`, `privileged`, host namespaces, `hostPath`) |
| medium | env and config key differences |
| low | anything else |

Values of env vars and of ConfigMap and Secret keys are never collected, so a different `DATABASE_URL` or `LOG_LEVEL` value between overlays gives no finding; only a key one overlay lacks does.

## Expected differences

```yaml
drift:
  presets: [replicas, resources, imageTags, hostnames, hpaBounds]   # the default
  allowlist:
    - "ConfigMap:data.FEATURE_*"
    - "Deployment:spec.template.spec.containers[*].env[name=LOG_LEVEL]**"
```

Leaving `presets` out gives the default set above; `presets: []` turns them all off.

| Preset | Ignores |
|---|---|
| `replicas` | `spec.replicas` |
| `resources` | any `resources` field, including an empty one |
| `imageTags` | a container or init container image that differs only in tag or digest |
| `hostnames` | the overlay name inside values (see above) |
| `hpaBounds` | HPA `minReplicas` and `maxReplicas` |
| `ingressClassAndIssuer` | Ingress class and cert-manager issuer (from #43) |
| `ipAllowlists` | KongPlugin `config.allow` and `config.deny` (from #43) |

The `rules` section of the config does not apply to drift, and naming a drift rule there is an error; the allowlist is how a difference is accepted.

Allowlist entries are field-path globs, optionally limited to one kind with `Kind:`. `*` matches within one path segment and `**` across segments, taking a bracketed item such as `env[name=a.b]` as one segment.

## Fixtures

`fixtures/drift/` holds labeled pairs of overlays, run by `TestDriftFixtures` with the default presets: an environment pair (staging vs `acme`, where only the prod HPA is drift), a clean tenant pair (`acme` vs `globex`), a drifted tenant (`umbrella`, no `runAsNonRoot` and an extra config key) and a near-miss tenant (`hooli`, which differs only where a preset expects it). The format is in [fixtures/README.md](../fixtures/README.md#drift-fixtures).

## Not covered yet

- Ingress, NetworkPolicy and KongPlugin are not in the snapshot until #43. They take part in matching and diffing once they are.
- Per-target drift in the v2 report waits for #41. `--format html` already renders a drift report, with the two overlays at the top.
- `make eval` scores the drift fixtures as the `drift` category ([evaluation.md](evaluation.md)).
