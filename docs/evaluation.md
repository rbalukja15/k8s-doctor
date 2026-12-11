# Evaluation

Detection quality is measured, not eyeballed. `make eval` runs the rule engine over every labeled fixture in `fixtures/`, and drift over every pair in `fixtures/drift/`, and prints:

- precision and recall per rule category, matching findings by rule ID, resource and field path (the inputs of the stable finding ID)
- the false-positive rate on clean and near-miss fixtures: the share of them with at least one unexpected finding
- every missing or unexpected finding, by fixture

It runs offline: no cluster, no network and no LLM. Manifest fixtures are built in-process with kustomize. `make eval` exits 1 on any mismatch, so it also works as a gate. `go run ./cmd/eval -json` prints the same numbers as JSON.

## How findings are counted

- **True positive:** an expected finding the engine produced.
- **False negative:** an expected finding it did not produce.
- **False positive:** a finding it produced that the fixture does not expect, counted only for the rules in the fixture's `rules:` scope (all rules for clean fixtures).

A finding is counted in its rule's category. A fixture counts toward a category when any rule of that category is in its scope.

## Results

| Category | Rules | Fixtures | TP | FP | FN | Precision | Recall |
|---|---|---|---|---|---|---|---|
| availability | 5 | 14 | 18 | 0 | 0 | 1.00 | 1.00 |
| drift | 2 | 4 | 3 | 0 | 0 | 1.00 | 1.00 |
| hygiene | 2 | 7 | 6 | 0 | 0 | 1.00 | 1.00 |
| images | 2 | 8 | 7 | 0 | 0 | 1.00 | 1.00 |
| probes | 2 | 7 | 3 | 0 | 0 | 1.00 | 1.00 |
| resources | 4 | 12 | 7 | 0 | 0 | 1.00 | 1.00 |
| security | 6 | 15 | 17 | 0 | 0 | 1.00 | 1.00 |
| **total** | | | 61 | 0 | 0 | 1.00 | 1.00 |

False-positive rate on clean and near-miss fixtures: 0.00 (0 of 26 with an unexpected finding).

These are the fixtures the rules were written against, so every one passes by construction: `make test` fails on any mismatch. The numbers are a regression baseline, not a claim about unseen manifests. They become informative as fixtures are added from real repositories (#37 and the M7 issues), each written before the rule change that handles it.

## LLM faithfulness

`make eval-llm` runs the same detection table, then asks the configured LLM provider to explain each finding the rule fixtures produce (144 today) and runs the faithfulness check from [cli.md](cli.md#flags) on every answer:

```console
$ export K8S_DOCTOR_LLM_ENDPOINT=https://llm.example.com/v1/chat/completions K8S_DOCTOR_LLM_API_KEY=...
$ make eval-llm CONFIG=.k8s-doctor.yaml
...
Faithfulness: 0.95 pass rate (137 passed, 7 rejected of 144 judged; 0 provider errors, 144 findings)
fixture: rule finding-id: unfaithful explanation: names "api", which is not part of the finding
```

The run also asks for a narrative for each root-cause group and reports that pass rate on its own line. The pass rate is passed over passed plus rejected. It measures how often answers stay clear of other objects in the snapshot, not how often they are true: an invented name or a wrong claim still passes. If every provider call fails, the run exits non-zero instead of printing an empty pass rate. Provider failures are counted apart, because they say nothing about the model's answers. `-json` prints `detection` and `faithfulness` objects. The run calls the provider once per finding, so it is not part of CI. The line above comes from a stub provider that names a wrong Deployment on every fourth answer, not from a real model. Real pass rates go in this file once the tool has run against a provider.

## Not covered yet

- No real model's faithfulness pass rate is recorded yet. Answers are not cached, so each `make eval-llm` run calls the provider again.
- The end-to-end GitOps layout in `fixtures/e2e/` is checked by its own test, not scored here, until results per target exist (#41).
