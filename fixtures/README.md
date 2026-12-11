# Fixtures

Labeled inputs with known expected findings. They are the ground truth for `make test` and for `make eval` ([evaluation](../docs/evaluation.md)).

## Layout

```text
fixtures/
├── _bases/                       # shared kustomize bases, not fixtures
├── clean/<name>/                 # no findings from ANY rule
├── kustomize/<name>/             # overlays exercising the manifest collector
├── e2e/<layout>/                 # whole repository layouts with several targets
├── drift/<name>/                 # labeled overlay pairs for k8s-doctor drift
└── <rule-id>/
    ├── positive/                 # the rule must fire, exactly as listed
    └── near-miss/                # looks like a problem, isn't: the rule stays quiet
```

Every directory containing an `expected.yaml` is a fixture; `e2e/` and `drift/` have formats of their own, described below. Next to it is the input:

- `snapshot.json`: a snapshot in the format from [ADR-0002](../docs/adr/0002-collector-and-snapshot.md). Required for cluster-only rules, which need the `runtime` section.
- `manifests/`: plain manifests or a kustomize overlay, read through the manifest collector exactly as `--manifests` would. Overlays can share bases from `fixtures/_bases/`, which holds no `expected.yaml` and so is not a fixture itself.
- `config.yaml` (optional): a config file in the `.k8s-doctor.yaml` format, loaded for this fixture only. Rules that need params get them here.

## `expected.yaml`

```yaml
description: "One sentence on what this fixture contains."
kind: positive            # positive | clean | near-miss
rules:                    # optional: only compare findings from these rules
  - probe-readiness-missing
findings:
  - rule: probe-readiness-missing
    resource: Deployment/shop/orders       # Kind/namespace/name, or Kind/name
    field: spec.template.spec.containers[name=app].readinessProbe
```

Matching is exact on rule + resource + field, the same inputs as the stable finding ID. Any missing finding is a false negative and any extra finding is a false positive; both fail the test.

- `clean` fixtures must list no findings and should leave `rules` empty, so they guard against false positives from every rule.
- `positive` fixtures must list at least one finding.
- `near-miss` fixtures usually list none; they exist to catch false positives on inputs that look wrong but are not (a limit without a request, an image pinned by digest, a Job without probes).

## Adding a rule's fixtures

1. Create `fixtures/<rule-id>/positive/` and `fixtures/<rule-id>/near-miss/` with a `snapshot.json` and `expected.yaml` each, scoped to the rule with `rules:`.
2. Make sure `clean/` fixtures still pass, or extend them if the rule covers a resource kind they lack.
3. Run `make eval-docs` to refresh the published results tables, then `make test`. `TestEveryRuleHasFixtures` fails if a registered rule has no positive, clean or near-miss fixture, and `TestDocsMatchEval` fails if the tables in README.md and docs/evaluation.md are stale.

## End-to-end layouts

`e2e/<layout>/` holds a whole repository, built target by target. `e2e/gitops/` is a synthetic Argo CD GitOps repo: a `webshop` base, a staging overlay, a shared prod layer and the tenants `acme`, `globex` and `initech`, with Kong and node-placement components and SealedSecrets holding fake ciphertext. All names are synthetic (`example.com`, documentation IP ranges).

Its `expected.yaml` has its own format:

```yaml
description: "..."
targets:                       # every path an Argo CD Application points at
  - path: deployables/webshop/overlays/prod/tenant/acme
    status: ok                 # ok | build-failed
  - path: deployables/webshop/overlays/prod/tenant/initech
    status: build-failed
    error: "is not in or below"   # substring of the build error
    loadRestrictor: none          # builds only with LoadRestrictionsNone
findings:                      # from every rule, each naming its target
  - target: deployables/webshop/overlays/prod/tenant/acme
    rule: probe-readiness-missing
    resource: Deployment/webshop-acme/acme-webshop
    field: spec.template.spec.containers[name=webshop].readinessProbe
```

`TestE2EGitOps` checks the target list against the Applications, builds each target with the manifest collector, and compares findings. Each rule issue that targets this layout adds its findings here.

## Drift fixtures

`drift/<name>/` labels a pair of kustomize overlays for `k8s-doctor drift`. Its `expected.yaml`:

```yaml
description: "A prod tenant that dropped runAsNonRoot and added a config key."
kind: positive                 # positive | clean | near-miss
base: ../../e2e/gitops/deployables/webshop/overlays/prod/tenant/acme   # relative to this directory
target: umbrella
findings:                      # drift rules only, with the default presets
  - rule: drift-field
    resource: Deployment/webshop-umbrella/umbrella-webshop
    field: spec.template.spec.securityContext.runAsNonRoot
```

An overlay that exists only for one fixture lives inside that fixture's directory and builds on the `e2e/gitops` layers. `TestDriftFixtures` runs each pair and requires at least one positive, clean and near-miss fixture.
