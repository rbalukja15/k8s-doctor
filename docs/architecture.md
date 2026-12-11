# Architecture

k8s-doctor is a pipeline with one deterministic core and an optional LLM layer on top.

```mermaid
flowchart LR
    subgraph Collect
        C1[Cluster collector<br/>read-only client-go] --> S
        C2[Manifest collector<br/>kustomize krusty] --> S
    end
    S[(Snapshot<br/>spec + runtime)] --> E[Rule engine<br/>deterministic findings]
    E --> G[Correlation<br/>deterministic groups]
    G --> L{LLM layer<br/>optional}
    L -->|explain / narrate| R
    G -->|--no-llm| R
    E --> P[Patch drafting<br/>kubeconform + re-run gate]
    P --> R[Report<br/>JSON → terminal / HTML]
```

## Stages

| Stage | Package | Issue | Status |
|---|---|---|---|
| Snapshot model | `internal/snapshot` | #6 | Done |
| Cluster collector | `internal/collector` | #7 | Done |
| Manifest / kustomize collector | `internal/collector` | #8 | Done |
| Cross-mode collector tests | `internal/collector` | #9 | Done (the real-API-server half runs in the kind CI job) |
| Rule engine, severity, finding IDs, config | `internal/rules`, `internal/config` | #10 | Done |
| Built-in rules | `internal/rules/checks` | #11, #12, #13 | Done |
| Fixtures and runner | `fixtures/`, `internal/fixtures` | #15 | Done |
| Overlay drift | `internal/drift` | #14, #28–#30 | Matching, field diff, `drift` command, eval scoring and HTML section done (#28–#30, #21, #19); per-target v2 report waits for #41 |
| LLM client, redaction, `--no-llm` | `internal/llm` | #26 | Implemented |
| Explain / correlate | `internal/llm`, `internal/correlate` | #16, #17 | Done: explanations and group narratives, both behind the faithfulness check |
| Patch drafting | `internal/patch` | #18 | Done for rule templates (`--patches`), behind the schema and re-run gates; LLM-drafted patches not started |
| GitOps targets | `internal/targets`, `internal/cli` | #38–#41 | Done: discovery (`targets`), `check --root` with per-target builds, `--load-restrictor` and its per-path config, `causedBy`, and the v2 report |
| Changed-target selection | `internal/targets` | #50 | Done: `--changed` and `--diff-base`, with a CI example in [ci.md](ci.md) |
| JSON + terminal report, CLI | `internal/report`, `internal/cli` | #20 | Done |
| HTML report | `internal/report` | #19 | Done (`--format html`), with root-cause groups and patches |
| Eval | `internal/eval`, `cmd/eval` | #21 | `make eval` and `make eval-llm` (faithfulness pass rate) done |

## Key contracts

- **Snapshot** ([ADR-0002](adr/0002-collector-and-snapshot.md)): `spec` in both modes, `runtime` in cluster mode only. Secret values and env literals never enter it. [ADR-0003](adr/0003-generic-objects-and-inspected-config.md) adds typed models for Ingress, NetworkPolicy, SealedSecret, Kong, cert-manager and Argo CD kinds, sanitized generic objects for everything else, and ConfigMap values only for keys the user opts in to.
- **Rule** (`internal/rules/rule.go`): `ID`, `Category`, `Severity`, `Modes`, `Description`, `Evaluate`. Rules fill resource, field path, message and evidence; the engine stamps rule ID, severity and the stable finding ID.
- **Finding ID**: `KD-` + the first 16 hex characters of SHA-256 over rule ID, resource reference (`Kind/namespace/name`) and field path. Severity overrides and message wording do not change it.
- **Not run**: a rule that is disabled, needs another mode, or panics is listed with a reason rather than silently producing nothing.
- **Config** (`.k8s-doctor.yaml`): per-rule `enabled` and `severity`, plus the drift allowlist. Unknown keys and unknown rule IDs are errors.

See [ADR-0001](adr/0001-stack-and-scope.md) for the language choice, the read-only guarantee and the LLM data policy.
