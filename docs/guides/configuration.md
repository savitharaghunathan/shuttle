# Configuration

Shuttle reads `shuttle.yaml` from the target repo. On `import repo`, Shuttle generates one if missing. You can also maintain it manually:

```yaml
default_worker: cursor
readonly_worker: cursor
allow_unrestricted: true # explicit consent; use local_sandbox: true when supported
work_root: .shuttle
retention_days: 30 # successful run data kept for this many days
delivery_mode: pr # pr (default), branch, or patch
budgets:
  max_active: 45m
  max_invocations: 12
  max_repairs: 2
  max_estimated_cost_usd_micros: 9000000 # $9.00
# Optional SDLC review repair loop. Enabled runs may make at most two repairs.
review_repair:
  enabled: true
  max_repairs: 2
test:
  command: ["go", "test", "./..."]
verification:
  compare_base: true
  allow_preexisting_failures: false
  protected_paths: ["internal/auth/**"]
  max_changed_files: 200
  max_diff_lines: 20000
  checks:
    - name: unit
      command: ["go", "test", "./..."]
      policy: required
      timeout: 10m
    - name: lint
      command: ["golangci-lint", "run", "./..."]
      policy: optional
open_pr:
  command: ["{{.ShuttleBin}}", "pr", "open", "--branch", "{{.Branch}}", "--issue", "{{.IssueRef}}"]
# ate:   # uncomment for --remote; see the remote workers guide (remote-workers.md)
#   endpoint: "127.0.0.1:8443"
#   atespace: shuttle
#   actor_template: shuttle-claude
#   task_url: "http://127.0.0.1:8000"
#   insecure: true
workers:
  cursor:
    bin: cursor-agent
    args: ["--trust", "--yolo", "{{if .Model}}--model{{end}}", "{{.Model}}", "--print", "{{.Prompt}}"]
  # Any CLI with a bin becomes a usable --agent:
  # goose:
  #   bin: goose
  #   args: ["run", "{{.Prompt}}"]
```

`review_repair` is opt-in and applies to the `sdlc` and `sdlc-headless` templates. The review worker receives the task, pinned candidate diff, verification evidence, and prior cycle summaries, and must return a version 1 JSON verdict. Invalid results, repeated findings, incomplete diffs, and exhausted repairs block at the review stage for a human decision. A passing review does not bypass the existing `approve_ship` gate.

Issue descriptions and spec files are untrusted prompt content. Shuttle bounds them to 1 MiB, but text filtering cannot reliably prevent prompt injection. Review the task before running it, and use `local_sandbox: true` when a supported sandbox is available; otherwise `allow_unrestricted: true` explicitly permits workers to run with the invoking user's privileges.

`--agent` and `--model` on `shuttle run` override the default worker for standard agent stages and are passed into preset arg templates (`{{.Prompt}}`, `{{.Model}}`). SDLC read-only stages (`plan`, `design`, `review`) use `readonly_worker` (falls back to `default_worker` when unset) and ignore `--agent`; `implement` uses `--agent`. `--yolo` is stripped from readonly stage argv. If `--model` is unset, empty template args are dropped so the CLI is not passed blank flags.

Delivery defaults to pull request mode (`delivery_mode: pr`). Set `delivery_mode: branch` to retain the verified local branch, or `delivery_mode: patch` to export an applicable binary patch and metadata under `shuttle artifacts <run-id>`. Override the repo default for one run with `shuttle run --delivery branch|patch|pr`. Local modes do not push or invoke GitHub; the final publish stage is handled by Shuttle after checks and any approval gate.

Imported repositories get a `test.command` only when Shuttle recognizes a Go, Node, or Python project marker. For an unrecognized project, configure a real command before unattended headless runs. A gated run with no command reports the test stage as skipped and waits for operator review; a headless run fails before publication. Older generated configs may contain `test.command: ["true"]`; Shuttle treats that legacy placeholder as skipped. Deliberate dry-run fixtures can set `test.allow_unverified: true` to permit a headless run to continue with an explicitly skipped check. This setting should not be used for production repositories.

Named `verification.checks` replace `test.command` for the test stage. Each check has a name, an argv command, a required or optional policy (required by default), and an optional timeout. Without named checks, the legacy `test.command` runs as one required check named `test`. Set `compare_base: true` to run the same checks at the pinned base SHA and candidate; a required baseline result that cannot be produced blocks delivery. A candidate failure blocks by default, including when the baseline also failed; set `allow_preexisting_failures: true` only when the repository explicitly permits known failures. Protected path glob matches and changed-file/line caps are reported and block delivery. `shuttle status --json` and the API run detail include each phase's command, SHA, outcome, duration, exit status, and log path, plus the diff summary.

`budgets` are optional limits shared by a run and child retries. `max_active` counts summed worker execution time and excludes approval waits; `max_invocations` counts each configured agent worker dispatch, including stage retries; `max_repairs` counts child retry runs; and `max_estimated_cost_usd_micros` uses estimated USD millionths (9,000,000 is $9). Unset or zero limits are unlimited. Resuming the same run keeps its usage; `shuttle retry` shares the parent's limits and counters. A cost limit requires the selected worker to declare estimated-cost reporting before dispatch, and each started call must return a cost value. Usage that a worker cannot report remains `null`/unknown in status. Run details show limits, used values, approval wait, worker attempts, and the reason a budget stopped a run.

Built-in agent presets: `claude`, `codex`, `opencode`, `cursor`. Add any other agent under `workers:` in `shuttle.yaml` and use `--agent <name>` — no code change required. List registered workers with `shuttle workers`. Also: `intake`, `shell`, `exec`, `manual`.

Sharp edge: repo-mutating presets such as `cursor` with `--yolo` should not be used for SDLC read-only stages. The embedded templates mark those stages `readonly: true`; if a local pipeline overlay sets `worker: cursor` on them, that overlay is choosing to give the agent write access.
