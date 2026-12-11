# CLI

```console
$ k8s-doctor --cluster                                   # the current kubeconfig context, read-only
$ k8s-doctor --cluster --context prod --namespace shop   # one context, selected namespaces
$ k8s-doctor --cluster --context dev,staging,prod        # several contexts, one v2 target each
$ k8s-doctor snapshot --cluster > snapshot.json          # collect only, analyze later or elsewhere
$ k8s-doctor --manifests deploy/overlays/prod           # a kustomize overlay, built in-process
$ k8s-doctor --manifests deploy/                         # a folder of plain manifests
$ k8s-doctor check --snapshot snapshot.json            # or simply: k8s-doctor --snapshot snapshot.json
$ k8s-doctor check --snapshot snapshot.json --format json > report.json
$ k8s-doctor check --snapshot snapshot.json --format html > report.html   # one self-contained page
$ k8s-doctor check --snapshot snapshot.json --report report.json --fail-on medium
$ k8s-doctor drift --base overlays/staging --target overlays/prod/tenant/acme   # overlay drift
$ k8s-doctor targets --root ~/src/gitops                 # the overlays a GitOps repo deploys
$ k8s-doctor rules                                      # list built-in rules
$ k8s-doctor schema                                     # JSON Schema of the report
```

Exactly one of `--cluster`, `--manifests` and `--snapshot` is required. `k8s-doctor snapshot` takes `--cluster` or `--manifests` and prints the snapshot JSON instead of a report, which is useful for sharing what was analyzed or building fixtures.

### Cluster mode

- Read-only: the collector only issues `get` (on namespaces) and `list` requests. [`deploy/rbac/readonly-clusterrole.yaml`](../deploy/rbac/readonly-clusterrole.yaml) is the minimal ClusterRole, plus a ServiceAccount and binding to run it under. For a single namespace, [`deploy/rbac/readonly-role-namespaced.yaml`](../deploy/rbac/readonly-role-namespaced.yaml) is a Role with no Secret access, used with `--namespace <ns> --skip-secrets`.
- Without `--namespace`, each kind is listed once across the cluster and system namespaces (`kube-system`, `kube-public`, `kube-node-lease`, `local-path-storage`) are dropped. Name namespaces with `--namespace` to narrow it, or to include a system namespace explicitly. Lists are paged, 500 objects at a time.
- Any refused or failed request fails the run, naming the resource and, for a 403, the missing grant. A partial snapshot would let rules pass on data they never saw.
- Expired or rejected credentials (a 401, an expired token, a failing exec plugin such as kubelogin, an OIDC refresh error) give one line instead of the client error: `context <name>: credentials expired or invalid, re-authenticate (e.g. run your kubelogin/oidc-login command) and retry`. A missing or failing plugin adds its name and exit code in parentheses; other plugin error text is never printed, since it can hold parts of a token. An API server that does not answer within `--timeout` or refuses the connection gives `context <name>: API server unreachable: <reason>`; on a timeout the reason also names a credential plugin waiting for a login. A TLS or certificate error is not `unreachable`: the server answered, so the context is `collect-failed` with the error.
- Several contexts (`--context a,b` or repeated, or `--all-contexts` for every context of the kubeconfig) are collected in parallel (up to 4 at once) and independently, each with its own `--timeout`, and listed sorted by name, and `check` writes a [v2 report](#multi-target-report-v2) with one target per context (`source` `context`). A context whose API server never answers, or whose credential plugin waits for a login, takes the whole `--timeout` and is reported `unreachable`, and since at most 4 run at once, a run can take up to ⌈contexts/4⌉ × `--timeout`; lower it (for example `--timeout 20s`) with `--all-contexts` on a kubeconfig that still lists old clusters. A context that could not be read is a target with status `auth-failed`, `unreachable` or `collect-failed` and the one-line reason, and every other context is still checked. The run then exits 1 after the report, and stderr names each context that was not read, so a CI job does not pass on a cluster nobody looked at. `--format html`, `--llm` and `--patches` are single-input for now. `snapshot` takes one context. The RBAC files are the same: each context needs the same read-only grant.
- Secrets and ConfigMaps are listed through the metadata API, so their values are never sent to k8s-doctor. In cluster mode the snapshot records their names only, not their key names. `--skip-secrets` leaves Secrets out entirely.
- `list` on Secrets cluster-wide is a sensitive grant even though k8s-doctor only reads metadata: anything using the same identity could read the values. Bind the ClusterRole only to k8s-doctor, or use `--skip-secrets` and drop the `secrets` entry.
- Pods, init container statuses (marked `init`) and Events go into `runtime`. Event messages are kept as controllers wrote them and can include names, URLs or other text you may not want to share; the snapshot's `source.cluster` is your kubeconfig context name. Review a snapshot before sharing it. Each Pod is attributed to its top-level workload (ReplicaSet to Deployment, Job to CronJob). Events retain their involved object and include an optional top-level owner for ReplicaSet or Job events. Jobs created by a CronJob are folded into the CronJob rather than listed as workloads.

### Manifests mode

- If the directory holds a `kustomization.yaml` (or `.yml`, or `Kustomization`), it is built in-process with kustomize's `krusty` API, exactly as `kustomize build` would. The overlay's `namePrefix`, `nameSuffix` and `namespace` are recorded, and `origins` maps every renamed object to the name in its source file, for drift matching (#28). Origins account for prefixes and suffixes set in any kustomization the overlay includes, not only its own, and strip generator hashes.
- Otherwise every `.yaml`, `.yml` and `.json` file under it is parsed, including multi-document files and `kind: List`. Hidden directories are skipped. A nested directory with its own kustomization is an error, because reading its files raw would skip the overlay: point `--manifests` at that overlay instead.
- Besides workloads, Services, PDBs, HPAs, ConfigMaps and Secrets, the manifest snapshot holds Ingresses (`networking.k8s.io/v1`), NetworkPolicies, SealedSecrets (key names only) and Kong plugins (config key names only), and every other object in sanitized generic form under `spec.objects`: `apiVersion`, `kind`, metadata and `spec`, with credential-looking keys, env literals, Helm values and URL credentials redacted ([ADR-0003](adr/0003-generic-objects-and-inspected-config.md)). Fields outside `spec` (a ClusterRole's `rules`, say) are not kept. Cluster mode does not collect these yet.
- Objects without a namespace get `default`, as the API server would assign.
- Kinds the snapshot does not model (Ingress, RBAC, CRDs, ...) are ignored.
- Secret and ConfigMap values and literal env values are dropped while parsing. Only names and key names reach the snapshot.
- Helm charts are out of scope. Render them first (`helm template ... > rendered/`) and point `--manifests` at the output.

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--snapshot <file>` | | Analyze a snapshot JSON file ([ADR-0002](adr/0002-collector-and-snapshot.md)). |
| `--cluster` | | Analyze a live cluster, read-only. |
| `--kubeconfig <file>` | `$KUBECONFIG` or `~/.kube/config` | Kubeconfig for `--cluster`. |
| `--context <name>` | current context | Kubeconfig context for `--cluster`. Repeatable or comma-separated with `check`: several contexts write a v2 report, one target each. |
| `--all-contexts` | off | With `--cluster`, check every context of the kubeconfig, one v2 target each. |
| `--namespace <ns>` | all but system namespaces | Namespaces for `--cluster`, repeatable or comma-separated. |
| `--skip-secrets` | off | With `--cluster`, do not list Secrets, so the identity needs no access to them. |
| `--timeout` | `2m` | Time limit for collecting from the cluster. |
| `--manifests <dir>` | | Analyze a folder of plain manifests, or a kustomize overlay built in-process. |
| `--config <file>` | `./.k8s-doctor.yaml` if present | Rule toggles, severity overrides and rule params ([rules](rules.md#configuring-rules)). |
| `--enable-rule`, `--disable-rule` | | Rule IDs, repeatable or comma-separated. Applied on top of the config file. Naming a rule in both is an error. |
| `--format` | `text` | `text`, `json` or `html`. |
| `--report <file>` | | Also write the JSON report to a file, whatever `--format` is. |
| `--fail-on` | `high` | Lowest severity that makes the exit code non-zero: `critical`, `high`, `medium`, `low` or `none`. |
| `--color` | `auto` | `auto` (only on a terminal, and never when `NO_COLOR` is set), `always` or `never`. |
| `--explain` | off | Print each finding's explanation under it in text output. |
| `--llm` | off | Send finding context with best-effort, pattern-based redaction to the configured LLM provider. Requires an `llm.provider` in the config; otherwise the command exits with a usage error. |
| `--patches` | off | With `--manifests`, draft a suggested patch for each finding that has a template and keep only patches that pass both gates. See [Patches](#patches). |
| `--schemas <dir>` | `$K8S_DOCTOR_SCHEMAS` or `.cache/schemas/v1.31.0-standalone-strict` | Kubernetes JSON schemas for the patch schema gate, fetched with `make schemas`. |
| `--load-restrictor` | `rootOnly` | Kustomize load restrictor for `--manifests`, `--root` and `drift`: `rootOnly` (files only in or below the overlay, kustomize's default) or `none` (`LoadRestrictionsNone`). |
| `--root <dir>` | | Check every kustomize target of a GitOps repository and write a v2 report. See [Targets](#targets). |
| `--targets <pattern>` | | With `--root`, only targets whose path matches. |
| `--fail-on-build-error` | off | With `--root`, exit 1 when any target fails to build. **Without it, a target that fails to build is not checked and does not fail the run**; set it in CI. |
| `--changed <path>` | | With `--root`, check only targets these changed files affect. Repeatable, comma-separated, or `-` to read one path per line from stdin. Paths are relative to the working directory. |
| `--diff-base <ref>` | | With `--root`, check only targets affected by `git diff --name-only <ref>...HEAD`. See [ci.md](ci.md). |
| `--no-llm` | off | Never call an LLM; explanations use deterministic rule descriptions and the report's `input.llm` is `false`. |

When `.k8s-doctor.yaml` contains an `llm` block, the `openai-compatible`
provider (also accepted as `openai`) uses `model`, optional `timeout` and
`retries`. Set `K8S_DOCTOR_LLM_ENDPOINT` and, when required, the
`K8S_DOCTOR_LLM_API_KEY` environment variable outside the repository config.
The endpoint must use HTTPS; HTTP is allowed only for loopback development.
Provider calls are disabled unless `--llm` is passed, and `--no-llm` always
disables them. The default request timeout is 30 seconds, with three retries
using exponential backoff; 429 responses honor `Retry-After` values up to two
minutes and skip retrying when the requested delay is longer. All LLM calls of
a run share a two-minute deadline; root-cause narratives run first and may use
at most half of it. Prompts use best-effort, pattern-based
credential redaction, include explicit instructions to treat cluster data as
untrusted, and cap context at 32 KiB. When a workload exceeds the context
budget, labels and selectors are trimmed first to preserve container, probe
and resource context where possible.
The provider must answer each finding with one JSON object,
`{"finding_id": "...", "explanation": "..."}`, and every answer goes through a
mechanical faithfulness check before it reaches the report. The check rejects
an answer that is not that object, whose `finding_id` is not the finding it
was asked about, or that names a namespaced object from the snapshot that
was not in the prompt (a neighboring Deployment, a Secret whose name was
redacted). Namespace names are not checked, since "default" is also an
ordinary word. A name counts as shown when it appears anywhere in the
prompt text, so a neighbor named `redis` passes when the workload runs a
`redis` image. The check catches mix-ups with other objects in the
snapshot. It does not catch a name the model invents or a claim that is
simply wrong, so a high pass rate is not a hallucination rate. Names are matched as whole,
case-sensitive words, so an object named like an ordinary word can cause a
sound answer to be rejected, which costs only the generated text.
Provider errors and rejected answers fall back to the rule description and
produce a warning on stderr. `input.llm` is true only when at least one generated explanation is
included in the report. The default configuration is offline.

## Inspected config values

By default no ConfigMap value reaches the snapshot, only key names. Rules that need values (gateway routes, upstream URLs) get them for the keys you name:

```yaml
inspect:
  configMapKeys: ["apisix.yaml", "*_SERVICE_URL"]   # path.Match patterns on ConfigMap keys
```

Matching values go into the snapshot's top-level `inspected` section, with URL userinfo and credential-looking query values scrubbed ([ADR-0003](adr/0003-generic-objects-and-inspected-config.md)). Each `${VAR}` placeholder in a value is resolved against the containers that use the ConfigMap, through `env` and `envFrom` (prefix included): from an inspected ConfigMap key it gets the value; from a ConfigMap key you did not name it is `unresolved: not-inspected`, with its source but not its value; from a Secret or SealedSecret it is `unresolved: secret` (Secret values are never read); and otherwise, or when two containers set it differently, `unresolved: unknown`. Rules may read the section; the text, JSON and HTML reports, the LLM prompts and the `snapshot` command never print it. Manifest mode only for now: with `--cluster` the setting is ignored with a warning. `inspect.configMaps` (`{namespace, name}` entries) is accepted for the cluster mode to come.

## Root causes

Findings about the same workload are grouped, and a group is reported only when it holds at least two. The grouping is deterministic and never comes from the LLM:

- A finding on a workload belongs to that workload. Runtime findings (OOM kills, crashloops) already name the workload that owns the pod.
- A finding on a PodDisruptionBudget joins the one workload the PDB selects. A PDB that selects several workloads, or none, stays a group of its own.
- Declared relations name the group when they cover its worst finding and, for findings about containers, hit the same container (a workload-level finding such as a missing PDB joins any): for example `container-oomkilled` with `resources-memory-limit-missing` is "Memory is unbounded and the container is being OOM-killed", and `hpa-missing-requests` with `resources-requests-missing` is "The autoscaler cannot work without resource requests". The list is `correlate.Relations`. Otherwise the title names the worst finding's rule and how many more there are.
- Groups come most severe first, then largest.

Text output lists the groups under "Root causes:" before the findings, and the HTML report links each group to its findings. With `--llm`, each group also gets a short narrative. It must come back as `{"group_id", "narrative"}`, may cite only finding IDs from that group, and goes through the same name check as explanations. A rejected narrative is dropped, and the group is still shown. Without `--llm`, groups have no narrative.

## Patches

```console
$ make schemas
$ k8s-doctor check --manifests overlays/prod/tenant/acme --patches
```

With `--patches`, `check` drafts a manifest change for findings whose rule has a template, and shows it under the finding as a unified diff of the object's YAML. Nothing is written to disk. The diff is of the object as k8s-doctor read it, normalized to sorted-key YAML without comments, and for a kustomize overlay of the built output, so `git apply` will not take it: carry the change over by hand. Each patch is drafted from the original object and gated on its own, so several patches on one container (privileged, root filesystem, run as root) can touch the same lines; apply them together and re-run `check` to confirm the combination. A patch is shown only if it passes two gates:

1. **Schema.** The patched object is validated with kubeconform, in strict mode, against the schemas in `--schemas`. Validation is offline. The default directory is relative to the working directory, so outside a checkout of this repo pass `--schemas` or set `K8S_DOCTOR_SCHEMAS`. A missing directory is an error that says to run `make schemas`; a directory without a kind's schema (a CRD, say) is reported as a setup warning, not as a failed patch.
2. **Re-run.** The patched object replaces the original in the manifest set and every enabled rule runs again. The patch is dropped if the finding it targets is still reported, or if any finding appears that was not there before.

A patch that fails a gate is dropped, and stderr says how many were. Templates exist for: `image-pull-policy-stale`, `security-privileged`, `security-privilege-escalation`, `security-root-filesystem-writable`, `security-run-as-root`, `resources-memory-limit-missing` (limit from the memory request), `probe-readiness-missing` and `probe-liveness-missing` (a TCP probe, only for a container with exactly one TCP port, since with several the first may be a metrics port; the liveness probe waits 30 seconds before its first check), `spread-missing`, `pdb-missing` (creates a PDB named after the workload, plus its kind when another workload has the same name), `pdb-blocks-drain` and `api-version-removed`. Some patches carry a note about what to check before applying, for example that a read-only root filesystem needs writable volumes for paths the app writes to. A template that cannot apply, such as a probe for a container with no ports, drafts nothing.

Patches are only drafted in manifest mode, because a cluster or snapshot has no source file to change. In a kustomize overlay the diff shows the built object; carry the change into the base or a patch in the overlay. The JSON report adds a `patch` object (`action` `modify` or `create`, `resource`, `diff`, `note`) to each patched finding, and the HTML report shows the diff under the finding.

## Targets

```console
$ k8s-doctor check --root ~/src/gitops
$ k8s-doctor check --root ~/src/gitops --targets 'deployables/*/overlays/prod/tenant/*' --format json --report k8s-doctor.json
$ k8s-doctor targets --root ~/src/gitops
$ k8s-doctor targets --root ~/src/gitops --targets 'deployables/*/overlays/prod/tenant/*' --format json
```

`check --root` checks every target of a GitOps repository in one run; `targets` only lists them, which helps when discovery finds more or less than expected. Targets are the directories that get deployed, found in this order:

1. **Argo CD Applications.** Every `Application` manifest under the root (any `.yaml`, `.yml` or `.json` file, in any folder) names its targets: `spec.source.path` and each `spec.sources[].path`, relative to the root. Several Applications on one path make one target that lists all of them.
2. **Leaf overlays.** Only when no Application under the root has a `path`: every kustomization that no other kustomization under the root references through `resources`, `components` or `bases`. Bases, shared layers and components are therefore not targets.

Sources that are not local targets are listed under "Skipped:" with a reason instead of failing the run: a Helm chart from a chart repository (`chart`), a local directory with a `Chart.yaml` and no kustomization, a path that does not exist under the root (usually another repository), a path that leaves the root, and an Application file that mentions `argoproj.io` but does not parse. An Application document that does not have the expected shape (for example `spec.sources` written as a map) is skipped the same way. A `ref`-only source, which only supplies values files, is ignored. In leaf mode, a kustomization that does not parse is skipped with the reason; since its references are unknown, what it includes may then be listed as targets. A file the walk cannot read (a dangling symlink, say) is listed as skipped too. An `ApplicationSet` is not read, since its paths are templates; it is listed as skipped so its overlays are not silently missing. A symlinked root is followed. An Application path, an Application file or a kustomization file that leads out of the root through a symlink is skipped. Hidden directories, `node_modules` and `vendor` are not searched, so in leaf mode a base used only by an overlay in one of them is listed as a target. A reference through a symlinked folder counts for the folder it points at.

`--targets` narrows the list with a pattern over the target path (`check --root` warns on stderr when it matches no target), in Go's `path.Match` syntax: `*` matches within one path segment and does not cross `/`. `targets --format json` prints `root`, `targets` (each with `path`, `source` `argocd` or `leaf`, and `applications`) and `skipped`.

`check --root` builds each target on its own, one after another (kustomize is not safe to run concurrently), and runs every enabled rule on it. A target that fails to build is reported with status `build-failed` and the kustomize error, and every other target is still checked; the run fails on it (exit 1) only with `--fail-on-build-error`, and otherwise a warning on stderr says how many targets were not checked. Skipped sources appear as targets with status `skipped`. Text output has one line per target (`ok` with its finding count and worst severity, `build-failed` with the error on one line, or `skipped` with the reason), then each target's root causes and findings, then a totals line. `--fail-on` applies to the worst finding across all targets. Finding IDs include the target path, so the same problem in two tenants has two IDs.

Some overlays read files outside their own directory (a shared patch, say) and only build with `--load-restrictor none`, as `kustomize build --load-restrictor=LoadRestrictionsNone` would. Pass the flag for every target, or name the targets in the config; the first entry whose `path` pattern matches the target path wins over the flag:

```yaml
kustomize:
  loadRestrictor:
    - path: "deployables/*/overlays/*/tenant/*"
      value: none
```

`none` lets a kustomization read any file the process can read. The config file is read from the working directory by default, so when CI checks a pull request from someone you do not trust, keep the config outside the checkout and pass it with `--config`; otherwise the pull request can add an entry itself. Values may be written `none`/`rootOnly` or as kustomize's `LoadRestrictionsNone`/`LoadRestrictionsRootOnly`.

When a target fails to build, k8s-doctor builds each local directory it includes through `resources` and `bases` on its own and follows the first one that fails, down to the deepest failing kustomization. Components are not tried, since a component often cannot build without the parent it patches; the parent's error names a broken component anyway. Each directory is built at most once per run, so a broken shared layer under many tenants does not slow the run down. Each directory is built with the target's load restrictor, not with a config entry of its own, since that is how it is loaded inside the target's build. That directory is reported as `causedBy`, relative to the root, with its own build error as `causeError`; the target's `error` keeps the target's own error, since the two can differ when both are broken. The text line shows the cause. A parent overlay that includes every tenant thus names the broken tenant. When every included directory builds, the target's own files are the problem and `causedBy` is empty.

With `--changed` or `--diff-base`, only the targets a change reaches are checked. A target depends on its kustomization files, every file they name (resources, patches, generator inputs, configurations, replacements and the like) and, through `resources`, `bases` and `components`, everything the kustomizations it includes depend on. A target without a kustomization depends on every file below it, and a changed Application file selects the targets it names. Each selected target lists the changed files that reached it; a change that reaches nothing prints "No target is affected" and exits 0. Skipped sources are listed only in a full run. [ci.md](ci.md) has a CI example.

`--root` writes the v2 report ([below](#multi-target-report-v2)); single-input runs keep writing v1. It supports `--format text` and `json`, `--report`, `--config`, `--enable-rule`, `--disable-rule`, `--fail-on`, `--color` and `--explain`; HTML, `--llm` and `--patches` are single-input for now.

## Drift

```console
$ k8s-doctor drift --base overlays/staging --target overlays/prod/tenant/acme
$ k8s-doctor drift --base overlays/prod/tenant/acme --target overlays/prod/tenant/globex --format json
```

`drift` builds two kustomize overlays with the manifest collector and reports what differs between them beyond the differences the `drift` section of the config expects ([drift.md](drift.md)). It works the same for two environments and for two tenants. Findings point at objects in the target, except an object the target lacks, which points at the base object.

It takes `--base` and `--target` (both required), plus `--config`, `--format`, `--report`, `--fail-on`, `--color` and `--explain` with the same meaning as for `check`. The exit codes are the same too, but `--fail-on` defaults to `medium`, so an object missing from one overlay or a config key difference fails the run; pass `--fail-on high` to fail on security differences only. Only the `drift` section of the config applies: per-rule settings under `rules` are for `check`, and naming a drift rule there is an error. Accept a difference with `drift.allowlist` instead. `--base` and `--target` must be different directories, symlinks included. Env var and ConfigMap or Secret values are not compared, only their names, so a clean run does not mean those values match. The JSON report has a `drift` object with the `path` and `overlay` name of each side, `input` describes the target, and `rules` lists the two drift rules. With `--format html` the page names the base and target overlays at the top.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | No findings at or above `--fail-on`. |
| 1 | Error: unreadable input or config, unknown rule ID, failed write; with `--root --fail-on-build-error`, a target that failed to build; with several contexts, a context that could not be read (1 wins over a findings code, as with `--fail-on-build-error`: the run is incomplete, and stderr names the context). |
| 2 | Usage error: bad flag value, no input or more than one. |
| 10, 11, 12, 13 | Findings at or above `--fail-on`; the worst is low, medium, high or critical. |

Codes 10–13 are distinct from 1 and 2 so a CI job can tell "the tool failed" from "the tool found problems". A typical gate:

```yaml
- run: k8s-doctor check --snapshot snapshot.json --report k8s-doctor.json --fail-on high
```

## HTML report

`--format html` writes one self-contained page: CSS and the one small script are inline and it makes no network requests, so it can be attached to a ticket or opened offline. It follows the system light or dark theme and prints cleanly. From the top:

- what was analyzed, or for `drift` the base and target overlays;
- a count per severity and the totals line;
- root-cause groups, each linking to its findings;
- a filter bar over the findings: severity, namespace, kind, rule and a free-text search over everything a finding shows, with a count of how many match (shown when there are at least two findings);
- the findings from most to least severe, each with its resource, rule, message, field path, evidence and explanation;
- the rules that did not run, and why.

Without JavaScript the filter bar stays hidden and every finding shows. The page is rendered from the same report as the JSON, and holds nothing the JSON does not. Each finding carries its `id` as `data-finding-id`. With `--patches`, each finding's suggested patch appears under it as a diff. `--report` still writes the JSON next to it.

## JSON report

The JSON report is the single source of truth: the terminal output, the HTML report and the eval harness (#21) are all rendered from it. It is validated by [`internal/report/schema/report.v1.json`](../internal/report/schema/report.v1.json) (JSON Schema draft 2020-12), which `k8s-doctor schema` prints.

| Field | Contents |
|---|---|
| `schemaVersion` | `"v1"`. Additive changes keep it; removals or renames bump it. |
| `tool` | Name and version. |
| `generatedAt` | UTC timestamp. Everything else is deterministic for the same input. |
| `input` | Mode, cluster context or path, overlay name, and whether the LLM was used. |
| `summary` | Total, counts for all four severities, worst severity, rules run and not run. |
| `findings` | Most severe first. Each has its stable `id`, `ruleId`, `severity`, `resource`, `fieldPath`, `message`, `evidence`, `category` and an `explanation` with `source` `rule` or `llm`. With `--patches`, a finding may also have a `patch` ([Patches](#patches)). |
| `groups` | Root-cause groups, most severe first, each with a stable `id` (`G-` plus a hash of the workload), a `title`, the `severity` of its worst finding, its `findingIds` and, with `--llm`, a `narrative`. See [Root causes](#root-causes). |
| `rules` | Every registered rule with its effective severity and `status` `run` or `not-run`, with a `reason` when not run. |

### Multi-target report (v2)

`check --root --format json`, and `check --cluster` over several contexts, write `schemaVersion` `"v2"`, validated by [`internal/report/schema/report.v2.json`](../internal/report/schema/report.v2.json), which `k8s-doctor schema v2` prints. Findings, groups and rules have exactly the v1 shape; a test keeps the shared definitions identical.

| Field | Contents |
|---|---|
| `schemaVersion`, `tool`, `generatedAt`, `rules` | As in v1. |
| `input` | Mode (`manifest`, or `cluster` with several contexts), `root` as given (a `--root` run), the `contexts` of a cluster run, the `--targets` `filter` if any, the `changed` files and `diffBase` of a run narrowed by a change, and whether the LLM was used. |
| `summary` | Number of `targets`, `byStatus` counts for `ok`, `build-failed`, `skipped`, `auth-failed`, `unreachable` and `collect-failed`, then the v1 totals across all targets: `total`, `bySeverity`, `worst`, `rulesRun`, `rulesNotRun`. |
| `targets` | In discovery order (sorted by name for contexts), skipped sources last. Each has `path` (the context name in a cluster run), `source` (`argocd`, `leaf` or `context`), `applications`, `overlay`, `status`, `error` (the build error, why it was skipped, or why a context was not read), `causedBy` (the deepest failing kustomization the target includes, when there is one) and `causeError` (its own build error), `notRun` (rules that ran for the run but failed on this target's objects, with the reason; the text line names them), `selectedBy` (the changed files that reached it, in a run narrowed by a change) and its own `findings` and `groups`. Only an `ok` target has findings. |
