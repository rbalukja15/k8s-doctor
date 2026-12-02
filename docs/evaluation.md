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

## Not covered yet

- `make eval-llm`, the LLM faithfulness pass rate, waits for the explain layer (#16).
- The end-to-end GitOps layout in `fixtures/e2e/` is checked by its own test, not scored here, until results per target exist (#41).
