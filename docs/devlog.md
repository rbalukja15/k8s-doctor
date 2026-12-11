# Devlog

Short notes on what was built and what was learned, newest first.

## 2026-12-11: Several kube contexts (#53)

- `--context a,b` (or repeated) and `--all-contexts` make `check --cluster` a v2 run with one target per context. Contexts are collected in parallel, each with its own timeout, and one that fails is a target with status `auth-failed`, `unreachable` or `collect-failed`; the others are still checked, and the run exits 1.
- Credential failures are classified before the user sees them: a 401, an exec plugin or OIDC error, an expired token. A failing exec plugin reaches the collector either as a "getting credentials" error, whose cause is appended to the message (a missing kubelogin is not fixed by logging in), or as the 401 a credential-less request gets. A 403 is never an auth failure: OIDC user names (oidc:alice) would otherwise look like one.
- client-go sends no credentials over plain http, so the tests run TLS httptest servers with `insecure-skip-tls-verify`. A server that answers every list with an empty list is enough for the collector to finish.

## 2026-12-11: Published eval table (#22)

- README.md and docs/evaluation.md carry the detection table between markers; `make eval-docs` rewrites both from `make eval`, and `TestDocsMatchEval` fails when either is stale, so the numbers cannot drift from the fixtures.
- The LLM pass rate is not generated: it needs a provider and costs a call per finding. The README quotes the recorded stub run and says no real model has been measured.

## 2026-12-11: Gateway upstreams (#52, manifest mode)

- Upstreams come from two places: inspected `*_URL` values (one URL each) and APISIX upstream nodes, inline on routes or listed. `${VAR}`s are filled from the inspected section's resolved placeholders; one from a Secret makes the upstream unverified rather than guessed.
- `svc.ns` is ambiguous with `example.com`. It counts as in-cluster only when `ns` is a namespace the output knows; `svc.ns.svc[.cluster.local]` always does. A short name is a Service in the config's namespace.
- There is no info severity, so "external dependency, unverified" is its own low rule, `upstream-unverified`, which can be disabled without losing `upstream-service-missing`.
- Cluster mode (live Services) is #54.

## 2026-12-11: APISIX routes (#51)

- `internal/apisix` reads the routes and upstreams of a standalone `apisix.yaml`: uri/uris, methods, plugins (raw, so any plugin's config can be read), inline upstreams and `upstream_id`. Upstream nodes come as a list or as a `host:port` map; both read into the same host list. Placeholders stay as written.
- The source is the snapshot's inspected section, so the rule sees exactly the values the user opted in to. A file of the overlay that is not a ConfigMap is not read yet.
- `apisix-mutation-route-unscoped` takes the plugin name, the permissions field and the scope separator as params, so it is not tied to authz-keycloak. A permission without a scope covers every method; a route with no `methods` accepts all of them.
- A broken `apisix.yaml` is a finding on its ConfigMap, not an error for the run.

## 2026-12-11: Inspected config values (#44, manifest mode)

- `inspect.configMapKeys` opts ConfigMap keys in to keeping their values, in a separate `inspected` section. Without it, ConfigMap values are still never decoded at all. With it, every ConfigMap's data is read during the build, because a `${VAR}` may come from a key nobody inspects; only matching keys are kept, and the rest is dropped with the builder.
- Placeholders resolve against the containers that use the ConfigMap, through env and envFrom (with its `prefix`). A value is copied out only from a key the user named; one from another key is `unresolved: not-inspected` with its source, so the opt-in holds. Containers that disagree make the placeholder unknown rather than a file-order guess. A variable from a Secret or SealedSecret is `unresolved: secret`, decided from key names alone. A literal env value would resolve it, but literals are dropped when the workload is read, so it is `unresolved: unknown` with `from: literal` rather than a reason to start keeping literals.
- The snapshot also records `env[].key` for `configMapKeyRef`/`secretKeyRef`, which resolution needs.
- The e2e GitOps base gained `ORDERS_SERVICE_URL=${CATALOG_SERVICE_URL}/orders` and `DATABASE_URL=postgres://webshop:${DB_PASSWORD}@db:5432/shop`: one resolves from the ConfigMap, the other is `unresolved: secret` (the SealedSecret has `DB_PASSWORD`), and the stored value is `postgres://[REDACTED]@db:5432/shop`.
- Cluster mode (`get` on the ConfigMaps in `inspect.configMaps`) is still to do.

## 2026-12-11: Referenced Secrets must exist (#48)

- The snapshot now keeps the names behind Secret and ConfigMap references, never values: `env[].ref` and `optional` for `secretKeyRef`/`configMapKeyRef`, `envFrom`, `imagePullSecrets`, `optional` on configMap and secret volumes, and the Secret sources of projected volumes. Both collectors share the normalizer, so cluster snapshots carry them too.
- Drift treats these as references: a tenant's `acme-webshop-db` and `globex-webshop-db` compare equal when both are the overlay's rename of `webshop-db`. A Secret a SealedSecret provides is resolved through the SealedSecret's rename.
- `secret-ref-missing` counts a SealedSecret by the Secret it creates (template name, else its own). cert-manager TLS secrets are known only through the Ingress that asks for them, so an issuer-annotated Ingress makes its `secretName` present for every workload in the namespace, not just for itself.
- Manifest mode only: the cluster collector can skip Secrets entirely (`SkipSecrets`), and then every reference would look missing.

## 2026-12-11: Host and TLS rules for Ingresses (#47)

- `ingress-internal-host-unrestricted` resolves each `konghq.com/plugins` name the way Kong does (namespace first, then cluster plugins) and only counts an enabled plugin of type `ip-restriction`. The plugin's name means nothing: `office-ip-allow` of type `cors` restricts nobody.
- Host patterns use `path.Match`, whose `*` stops only at `/`, so in a hostname it spans dots. `*.internal.example.com` matches `a.b.internal.example.com`, which is what an "internal zone" pattern should do; TLS wildcards are the opposite and cover one label, as certificates do.
- `ingress-tls-host-uncovered` skips Ingresses with no `tls` section: an HTTP-only Ingress is a choice, not a missing certificate.
- `ingress-tls-secret-shared` counts distinct hosts per namespace and secret across Ingresses, since cert-manager merges them into one certificate. `maxHosts: 0` or no params means the default of 1.

## 2026-12-11: Ingress rules (#46)

- `ingress-issuer-mismatch` maps each ingress class to the cert-manager issuer its Ingresses must use, from rule params. Only mapped classes are judged, so a repo with a class nobody configured gets no noise. TLS with no issuer annotation on a mapped class is flagged too, since the certificate then never gets requested.
- `kong-plugin-missing` resolves `konghq.com/plugins` names against KongPlugins in the Ingress's namespace and KongClusterPlugins, after kustomize has run, so a `namePrefix` that renamed the plugin but not the annotation shows up.
- Fixtures can carry a `config.yaml` beside `expected.yaml`; the fixture tests and `make eval` load it, which is how a rule with required params gets tested.
- Both rules are manifest-only until the cluster collector lists these kinds.

## 2026-12-11: More kinds in the snapshot (#43, manifest mode)

- Ingress, NetworkPolicy, SealedSecret and KongPlugin/KongClusterPlugin get typed models; every other object is kept as a sanitized generic object, as ADR-0003 decides. Snapshot schema is now `v1alpha2`; `v1alpha1` snapshots still load.
- SealedSecret ciphertext, template data and Kong plugin config values decode into the same value-discarding type as Secret data, so they are never held as strings.
- Generic specs are walked once: credential-looking keys are redacted whatever the value's type (keys ending in `name` kept, so `secretName` survives), `{name, value}` entries lose their value under env-like keys (`env`, `extraEnv`, `envVars`, `environment`, ...) and `parameters`, but not elsewhere, since HTTPRoute header matches have the same shape and are routing data; env maps keep only their keys, Helm `values` blobs are redacted, and URLs lose userinfo and `?token=` style values. Annotations on every kind get the same key and URL treatment. An unmodeled document that does not decode, has no name (a `values.yaml` with a `kind:` key) or repeats an object (one Application per environment folder) is skipped, keeping the first, since those kinds were skipped entirely before. `last-applied-configuration` is dropped everywhere; KongCredential is metadata only; specs over 64 KiB are left out with a note.
- Selectors keep `nil` (absent) apart from `{}` (everything), since a NetworkPolicy with `podSelector: {}` means every pod.

## 2026-12-11: Rule parameters (#45)

- Rules that need user values implement `rules.ParamRule`: a typed params struct, `WithParams` returning a configured copy, and a YAML example. The registry keeps the unconfigured rule; the engine configures each one once per run.
- The engine decodes `rules.<id>.params` with unknown fields disallowed and rewrites `encoding/json` errors into config terms (`unknown key "nmes"`, `limit: must be an integer, not string`), prefixed with the rule ID.
- A rule that cannot run without params says so through `ErrParamsRequired` and is reported once under "not run". A disabled rule is never asked for params.
- `k8s-doctor rules` gets a PARAMS column and, for each rule with params, its fields (from `json` names and `doc` struct tags) and an example config block.

## 2026-12-11: Checking only what a change affects

- A target's dependencies are computed from its kustomization files, not from the directory tree: a README next to an overlay does not select it, while a shared patch three levels up does. Every field that names a file is followed (patches, generator `files` and `envs`, `configurations`, `replacements`, and so on), and included directories recursively.
- A deleted file still counts: the path a kustomization names is a dependency whether or not it exists, so deleting a referenced file selects the target, whose build then fails visibly.
- `--diff-base` uses `<ref>...HEAD`, the merge-base diff a merge request shows, so commits landing on the target branch meanwhile do not widen the selection.

## 2026-12-11: Load restrictor and the broken child

- `--load-restrictor none` maps to kustomize's `LoadRestrictionsNone`; the config can set it per target path, and the most specific use (the initech tenant reading a shared patch) needs only that one entry. It applies to `--manifests`, `--root` and `drift` alike, so the same overlay builds the same way everywhere.
- To name the tenant that breaks a parent overlay, the failing target's included directories are built one by one and the first failure is followed down. Components are not followed at all: a component may not build without the parent it patches, and would then be blamed for someone else's missing file.

## 2026-12-11: Checking a whole repository

- `check --root` builds each target on its own, and a broken overlay becomes a `build-failed` result instead of ending the run. On the GitOps fixture the initech tenant fails (it needs `LoadRestrictionsNone`) and the other three are still checked.
- Kustomize fills its OpenAPI schema in package globals on first use, without a lock, and the race detector caught two parallel builds racing on it. Builds now take a lock, and since the build is the slow part, targets are simply checked one after another.
- The v2 report wraps v1's findings, groups and rules unchanged. The v2 schema copies v1's `$defs` rather than referencing the other file, so each schema stands alone for consumers; a test fails if the copies drift apart.
- Finding IDs in a multi-target run hash the target path too. Two tenants often differ only by namespace, but not always, and a CI job that tracks findings by ID must not merge two tenants' problems.
- Kustomize puts the root cause at the end of a long, multi-line error, so the per-target text line keeps the start and the end and elides the middle; the JSON keeps the whole error.

## 2026-12-11: GitOps target discovery

- Argo CD Applications are the list of what gets deployed, so they win whenever the repo has one. Leaf overlays (kustomizations nobody references) are the fallback, and on the GitOps fixture both give the same four overlays.
- "Not a local target" is a result, not an error: Helm charts, other repositories and paths leaving the root are listed as skipped with a reason. A file that mentions `argoproj.io` but does not parse is reported the same way, so a broken Application is not silently missing from the list.
- Whether a path belongs to another repository is decided by whether it exists under the root, not by comparing `repoURL` with the git remote. A repo cloned under another URL, or mirrored, would otherwise lose every target.

## 2026-12-11: Validated patches

- Patches come from per-rule templates, not the LLM: each edits a deep copy of the parsed manifest at the finding's field path (`containers[name=app]`-style segments), or creates a new object for `pdb-missing`. LLM-drafted patches for rules without a template are left for later; they would go through the same gates.
- Gate one validates the patched object with kubeconform v0.7.0 (v0.8.0 needs Go 1.26) against the same offline schemas `make schemas` fetches. Gate two swaps the object into the manifest set and re-runs the engine; the patch survives only if its finding is gone and no new finding ID appears.
- The re-run gate earned its place on the first run: setting `privileged: false` alone uncovered `security-privilege-escalation`, because a privileged container implies escalation. The template now sets both.
- The diff is a small LCS unified diff of the object's YAML, so the module takes no diff dependency.

## 2026-12-11: Root-cause groups

- Findings group by the workload they are about; a PDB finding joins the one workload its selector picks. Only groups of two or more are reported, so a lone finding stays just a finding.
- A short table of declared relations (OOM kill plus no memory limit, HPA plus no requests, mutable tag plus stale pull policy...) names a group. The first draft took the first relation that matched. That put a critical `security-privileged` finding under "Replicas are not protected against node loss", because the same Deployment also lacked a PDB and spread. A relation now names the group only if it covers the group's worst finding; otherwise the title leads with that finding's rule.
- The LLM writes the narrative and nothing else. The answer must name its group, may cite only that group's finding IDs, and passes the same name check as explanations. `make eval-llm` scores narratives on their own line.

## 2026-12-07: LLM explanations with a faithfulness check

- `--llm` now asks for `{"finding_id", "explanation"}` per finding and checks the answer mechanically before it reaches the report. A wrong ID, a reply that is not the object, or a name of a snapshot object the prompt never contained are rejected, and the rule description stands in.
- "Names a resource not in the finding" became "names an object that was not in the prompt". The prompt already carries the workload, its pods and events, so the model may mention what it was shown and nothing else. That also catches a name that redaction removed: a Secret in a `secret` evidence key is `[REDACTED]` in the prompt, so an answer that names it anyway is rejected.
- Namespace names are not checked: "default" is in nearly every cluster and in nearly every piece of Kubernetes advice, so checking it rejected answers that said "by default".
- The check catches mix-ups with other snapshot objects, not invention. A name that exists nowhere, or a wrong claim, passes. The pass rate is reported as exactly that, not as a hallucination rate.
- Replies are redacted after they are parsed and checked. Redacting the raw JSON first let a phrase like "password: x" at the end swallow the closing quote, and a good answer was then reported as unfaithful.
- Matching is on whole words with Kubernetes spelling. An object called `cache` or `api` can trip a sound answer, which only costs the generated text. False rejections are cheaper than false acceptances here.
- `make eval-llm` explains every fixture finding and reports the pass rate. With a stub that names a neighbor on every fourth answer, only 7 of 144 were rejected: most fixtures have no `api` object, so naming one is not naming a real resource. The check judges names against the snapshot, not against a word list.

## 2026-12-04: HTML report

- `--format html` on `check` and `drift` writes one page with severity counts, root-cause groups, the findings most severe first, and the rules that did not run. CSS is inline and the page makes no external requests, so the file works offline and as a ticket attachment.
- It is a `html/template` over the report struct, so it renders the same from a report read back from JSON as from a fresh run; a test checks exactly that, and another feeds markup through every field to check it is escaped.
- A test renders every fixture and checks each finding appears once, in severity order, with nothing that would load another resource.
- Long field paths are unbreakable strings, and the first version scrolled sideways on a phone. Everything in the page now wraps anywhere.
- The findings list has filters for severity, namespace, kind and rule, plus a text search. That is the one bit of script on the page, inline, and without it the page simply shows everything. On a multi-tenant run, picking a tenant's namespace is the quickest way to see what one team has to fix.
- Root-cause groups already render when present, so the page fills in once #17 produces them. Suggested patches get their block when #18 drafts them.

## 2026-12-02: Eval harness

- `make eval` scores every rule and drift fixture offline and prints precision and recall per category, the false-positive rate on clean and near-miss fixtures, and each mismatch. A test runs it twice and checks the output is identical.
- Everything scores 1.00, which says little on its own: these are the fixtures the rules were written against. The harness earns its keep as fixtures come from real repositories, written before the rule that handles them.
- The fixture count per category counts every fixture whose scope includes a rule of that category, so clean fixtures count for all of them. Counting only fixtures with findings hid how much near-miss coverage each category has.

## 2026-11-24: Drift 3/3: the drift command

- `k8s-doctor drift --base <overlay> --target <overlay>` builds both overlays, matches and diffs them, and writes the same report as `check`, with a `drift` object naming the two sides. Exit codes and `--fail-on` work as for `check`, so a CI job can gate on drift the same way.
- Labeled drift fixtures under `fixtures/drift` cover an environment pair and a clean tenant pair from `e2e/gitops`, plus two tenants built for the purpose on the same layers: `umbrella`, which drifted, and `hooli`, which differs only where the presets expect it. `make eval` will score them once it exists (#21).
- The HTML section (#19) and per-target drift in the v2 report (#41) wait for those issues.

## 2026-11-24: Drift 2/3: field diff and allowlist

- Matched objects are flattened to manifest-style field paths, with list items addressed by name, and compared. ConfigMap and Secret keys compare by name only, which is enough to catch a config key one tenant has and the other lacks.
- Most expected differences are not paths but values: a reference to a renamed object, the overlay's namespace, a tenant name inside a hostname. Those are normalized before comparing, so the allowlist stays short. The `hostnames` preset replaces the overlay's name only inside hostname-shaped values. A first version replaced it everywhere, which would have hidden an `environment: staging` vs `environment: prod` label, the very drift this exists to catch.
- `imageTags` compares images without their tag or digest instead of skipping the image path, so a changed registry or repository still shows.
- The two GitOps tenants come out with no drift at all, and staging vs a prod tenant only with the HPA that the prod layer adds, which is the baseline the eval fixtures in #30 will build on.

## 2026-11-24: Drift 1/3: matching objects across overlays

- Objects match on kind plus the name they have in their source file. The collector records that name as `origins` in the snapshot, so drift needs only two snapshots, not the repositories.
- kustomize strips its own name-tracking annotations at the end of a build, and the code that keeps them is internal to kustomize. So the collector reads the kustomization tree instead: every directory reachable through `resources`, `bases` and `components`, with each one's `namePrefix` and `nameSuffix` combined the way kustomize applies them (outer prefix first, inner suffix first), plus the generator names whose output gets a hash. A prefix set in a parent of the tenant overlay is found the same way as one in the tenant itself.
- Namespaces and CRDs never get a prefix, and generator hashes use kustomize's own ten-character alphabet, so `app-production` next to an `app` generator keeps its name. One limit remains: affixes are not tied to the directory an object came from, so an unprefixed object whose name starts like a sibling branch's prefix loses that part. A test pins it.
- An overlay's own Namespace object matches across overlays whatever it is called. Two objects with one source name in two namespaces of one overlay are kept apart rather than guessed at.
- An object in one overlay only becomes a `drift-resource-missing` finding, for example the HPA the prod layer adds and staging lacks.

## 2026-11-24: End-to-end GitOps fixture

- `fixtures/e2e/gitops` is a synthetic copy of a multi-tenant Argo CD repo: a base, a staging overlay, a prod layer that tenants build on, two kustomize Components, SealedSecrets and Applications. Later M7 issues test against it.
- Building it found two traps a real repo hits. kustomize refuses a tenant that lists its parent directory as a resource (a cycle), so the prod layer lives beside the tenants in `prod/common`. And `namePrefix` renames a KongPlugin but not the `konghq.com/plugins` annotation that names it; the tenants fix it with a `replacement`, and the test checks the reference on the rendered YAML. That second one is a candidate rule.
- `initech` reads a patch from outside its directory, so it builds only with `LoadRestrictionsNone`. It is listed as `build-failed` until #39 adds the flag, and the test checks it does build without the restriction.
- The layout is clean under all 19 current rules, so `expected.yaml` lists no findings yet.

## 2026-11-20: Rules batch 3: crashloops, OOMKills, spread, HPA requests, removed APIs

- `pod-crashlooping` and `container-oomkilled` read the runtime section, so they run in cluster mode only. They report against the owning workload's container path, not the Pod, and group replicas: ten crashing replicas of one Deployment are one finding, with the pod names in the evidence. A bare Pod is reported as itself.
- A crashloop is either `CrashLoopBackOff` now, or 5 or more restarts on a container that is not ready. The count catches a container caught between back-offs; it is ignored on a ready container because restart counts never reset, and a pod with five restarts over two months is not crashlooping. The snapshot has no collection time, so OOM kills cannot be filtered by age; the finding carries `lastOOMKilledAt` instead. `rollout-pods-not-ready` (#54) will cover pods that are merely not ready, so the two stay apart.
- `spread-missing` is low severity: since 1.24 the scheduler spreads pods across nodes and zones by default, so a missing constraint is a soft risk, not a broken workload.
- `hpa-missing-requests` checks every container of the target, because utilization is computed over all of them and one missing request disables the metric.
- `api-version-removed` uses a static table rather than discovery, so it works offline and on manifests no current schema would accept. It only sees kinds the snapshot models today; generic objects (#43) will extend it to Ingress, RBAC and CRDs, which the table already lists.

## 2026-11-20: Rules batch 2: PDBs, securityContext, risky defaults

- Nine rules: `pdb-missing`, `pdb-blocks-drain`, four securityContext rules (root, privileged, privilege escalation, writable root filesystem), `security-host-path`, `security-host-namespace` and `namespace-default`.
- PDB rules use the fewest replicas a workload can run: its HPA's `minReplicas` when one targets it. A `minAvailable: 2` PDB on a Deployment the HPA can scale down to 2 blocks drains at exactly that moment.
- The snapshot keeps only a PDB's `matchLabels`, so a PDB that selects with `matchExpressions` alone looks like it selects everything. That can hide a missing PDB but never invent one, which is the right way to be wrong for a default-on rule.
- Security rules cover init containers too, and treat container fields as overriding pod fields one by one, as the kubelet does. A privileged container is reported once, by `security-privileged`, rather than also as privilege escalation.
- The clean fixtures had to be hardened to stay clean, which is itself a useful check that the rules are satisfiable with ordinary manifests.
- Thresholds (2 replicas for HA) are constants for now; rule parameters arrive with #45.

## 2026-11-16: Cross-mode collector tests

- One set of manifests (`internal/collector/testdata/crossmode`, all five workload kinds plus Service, PDB, HPA, Secret and ConfigMap) is collected in manifest mode and, after `kubectl apply` in kind, in cluster mode. The `spec` sections must match once server defaults are accounted for.
- The test found a real mismatch: the API server turns an absent pod `securityContext` into `{}`. The normalizer now records an empty one as absent in both modes.
- The comparison fills unset fields with their server default rather than dropping the field, so it cannot hide a manifest that sets a different value.

## 2026-10-22: Read-only cluster collector

- client-go typed clients for workloads and runtime, plus the metadata client for Secrets and ConfigMaps so values never cross the wire. The cost is that cluster snapshots carry no key names.
- Pods are attributed to their top-level workload through owner references (ReplicaSet to Deployment, Job to CronJob), using one ReplicaSet and Job list per namespace instead of a lookup per Pod.
- `deploy/rbac` ships the minimal ClusterRole. A unit test keeps it in sync with the resources the collector reads, and `make test-kind` runs the collector as a ServiceAccount bound only to that role, then checks no planted Secret, ConfigMap or env value appears in the output.
- The fake clientset test also asserts that every request the collector makes is a `get` or `list`.

## 2026-10-22: Manifest and kustomize collector

- Overlays are built in-process with kustomize's `krusty` API, so generators, patches, image overrides and name prefixes behave exactly like `kustomize build`.
- Normalization from typed Kubernetes API objects to the snapshot lives in one place (`internal/collector/normalize.go`) so the cluster collector (#7) reuses it, which is what keeps the spec section identical across modes.
- Secrets and ConfigMaps are decoded into a struct whose value type discards its input, so values are never held as Go strings, not just left out of the output. A test greps the snapshot for every planted value.
- Dependencies are pinned to the newest releases that still build on Go 1.24 (k8s.io/api v0.34.10, kustomize/api v0.21.1). Moving the module to a newer Go would unlock current releases.

## 2026-10-22: CLI and JSON report

- Versioned JSON report (`v1`) with a JSON Schema that every fixture's report is validated against in tests. Terminal output and, later, HTML and eval all render from it.
- Exit codes 10–13 encode the worst severity at or above `--fail-on`, kept apart from 1 (error) and 2 (usage) so CI can tell a broken run from a failing one.
- `--enable-rule`/`--disable-rule` layer over the config file; naming one rule in both is an error rather than a silent precedence rule.

## 2026-10-21: Foundations

- Scaffolded the Go module, Makefile, lint (golangci-lint v2 with gofumpt/goimports), pre-commit hooks and CI.
- Wrote ADR-0001 (Go, read-only, rules find and the LLM explains, LLM data policy) and ADR-0002 (snapshot schema split into spec and runtime).
- Built the rule engine: severity model, stable finding IDs, mode-aware rules with an explicit "not run" list, config file with rule toggles and severity overrides.
- Defined the fixture format and a runner that diffs actual against expected findings, plus a test that fails if any rule lacks positive, clean and near-miss fixtures.
- First rule batch: resource requests, memory limits, readiness and liveness probes, mutable image tags, stale pull policy, single-replica Deployments.

Decisions worth remembering:

- A limit without a request is not flagged as a missing request, because Kubernetes copies the limit into the request.
- CPU limits are deliberately not required; only memory limits are, since exceeding a CPU limit throttles while unbounded memory can take down the node.
- `imagePullPolicy` is only flagged when it is explicitly `IfNotPresent`/`Never` on a mutable tag. Left unset, Kubernetes defaults it to `Always` for `:latest`.
