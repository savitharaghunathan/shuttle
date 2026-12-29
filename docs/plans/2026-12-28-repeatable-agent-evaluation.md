# Repeatable agent evaluation

Tracks [issue #34](https://github.com/savitharaghunathan/shuttle/issues/34).

## Fixture set

`internal/eval/fixtures/v1.json` is the pinned fixture manifest. It contains one bug fix, feature, refactor, failing test, and ambiguous request. Each fixture declares independent acceptance checks, constraints, and escalation when expected. The fixture version and starting revision must be copied into every run record; change the fixture version when task wording or checks change.

## Running and comparing workflows

The CI suite runs deterministic local tests only. It never starts model workers or publishes changes. `internal/eval.Compare` drives the same pinned fixtures through each named workflow using an `eval.Executor`, validates fixture/version/revision provenance, requires isolated workspaces, and rejects publication-enabled records. An executor declaring paid or network access is rejected unless the caller uses `CompareWithOptions` and sets `AllowPaidOrNetwork`. Compare `fast-pr` and `full-sdlc` with the same budgets and starting revisions.

Store one JSON `internal/eval.Record` per attempt group, retaining failed and abandoned runs. `WriteRecords` and `ReadRecords` persist these as JSON lines. Set `publication` to false, include agent/model/workflow/budget/attempt provenance, and leave `cost_usd` null when usage is unavailable. `SummarizeWorkflows` rejects unequal fixture sets and reports run denominators, acceptance fraction, accepted runs without human repair, first-pass success, intervention count and fraction of runs intervened on, repair attempts, median active seconds, known cost, cost per accepted change with known cost, unknown-cost count, and failures. Never omit failed runs from the denominator.

Example record:

```json
{"fixture_id":"bug-fix","fixture_version":1,"starting_revision":"<git revision>","agent":"fake","model":"deterministic","workflow":"fast-pr","budget":4,"attempts":1,"accepted":true,"human_repair":false,"interventions":0,"active_seconds":12,"cost_usd":null,"publication":false}
```

Inspect the pinned fixture set and summarize persisted workflow records with:

```sh
shuttle eval fixtures
shuttle eval report results.jsonl
```

To run the deterministic fixture and reporting checks:

```sh
go test ./internal/eval
```
