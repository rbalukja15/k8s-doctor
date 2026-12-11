# Running k8s-doctor in CI

On a merge request, check only the overlays the change affects. `check --root` with `--diff-base` asks git which files changed since the merge base and checks every target that reaches one of them: a tenant's own files select that tenant, a base or shared component selects every overlay that includes it, directly or through other kustomizations, and a changed Argo CD Application selects the targets it names. A change that reaches no target (a README, a CI file) checks nothing and exits 0.

The job needs the target branch in its clone for `--diff-base` to find the merge base; a shallow clone of one commit is not enough.

## Example: GitLab-style pipeline

Two stages: a report-only run that always passes and keeps the JSON as an artifact, then a gate that fails the pipeline on high or critical findings and on overlays that no longer build.

```yaml
stages: [report, gate]

variables:
  GIT_DEPTH: "0"   # full history, so the merge base is available

k8s-doctor:report:
  stage: report
  image: ghcr.io/example/k8s-doctor:latest   # or install the release binary
  script:
    - git fetch origin "$CI_MERGE_REQUEST_TARGET_BRANCH_NAME"
    - >
      k8s-doctor check --root . --diff-base "origin/$CI_MERGE_REQUEST_TARGET_BRANCH_NAME"
      --load-restrictor rootOnly --fail-on none --color always
      --report k8s-doctor.json
  artifacts:
    when: always
    paths: [k8s-doctor.json]
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"

k8s-doctor:gate:
  stage: gate
  image: ghcr.io/example/k8s-doctor:latest
  script:
    - git fetch origin "$CI_MERGE_REQUEST_TARGET_BRANCH_NAME"
    - >
      k8s-doctor check --root . --diff-base "origin/$CI_MERGE_REQUEST_TARGET_BRANCH_NAME"
      --fail-on high --fail-on-build-error --color always
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
```

Notes:

- The text log starts with one line per selected target and the changed files that selected it, then the findings per target, then a totals line. The JSON report (`--report`) is the v2 report described in [cli.md](cli.md#multi-target-report-v2); each target has `selectedBy`, and `input.changed` lists every changed file under the root, plus any file above it that selected a target, as a `../` path.
- Overlays that read files outside their own directory need `--load-restrictor none`, or a `kustomize.loadRestrictor` entry for their paths in `.k8s-doctor.yaml` ([cli.md](cli.md#targets)). Commit that config to the repository so local runs and CI agree. If merge requests can come from people you do not trust, keep the config outside the checkout and pass `--config` instead, since a merge request could otherwise add a `none` entry of its own.
- Another CI system works the same way: pass `--diff-base <ref>` where the target branch is fetched, or give the changed files yourself with `--changed`, repeatable or `-` to read one path per line from stdin, for example `git diff --name-only origin/main...HEAD | k8s-doctor check --root . --changed -`.
- On the default branch, run without `--diff-base` to check every target.
- What counts as reaching a target: the files its kustomizations name, at any depth, and everything under a directory without a kustomization (including the target itself when it has none). A deleted or moved file counts by its old path, and so does any file under a named directory that was deleted. Helm charts are not rendered by k8s-doctor, so `helmCharts` and their values files are not followed.
- `--changed -` with nothing on stdin checks nothing and says so on stderr, since an empty pipe is also what a failed `git diff` step looks like. `input.changed` is then an empty list in the JSON, while a run that was not narrowed has no `changed` at all. `input.changed` lists only changed files under `--root`, relative to it; a file elsewhere in the repository is left out of the list and the count.
- A target whose kustomization cannot be read is always selected, so its build failure is reported rather than skipped.
