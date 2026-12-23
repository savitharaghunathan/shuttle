# Configuration

Shuttle reads `shuttle.yaml` from the target repo. On `import repo`, Shuttle generates one if missing. You can also maintain it manually:

```yaml
default_worker: cursor
readonly_worker: cursor
work_root: .shuttle
test:
  command: ["go", "test", "./..."]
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

`--agent` and `--model` on `shuttle run` override the default worker for standard agent stages and are passed into preset arg templates (`{{.Prompt}}`, `{{.Model}}`). SDLC read-only stages (`plan`, `design`, `review`) use `readonly_worker` (falls back to `default_worker` when unset) and ignore `--agent`; `implement` uses `--agent`. `--yolo` is stripped from readonly stage argv. If `--model` is unset, empty template args are dropped so the CLI is not passed blank flags.

Imported repositories get a `test.command` only when Shuttle recognizes a Go, Node, or Python project marker. For an unrecognized project, configure a real command before unattended headless runs. A gated run with no command reports the test stage as skipped and waits for operator review; a headless run fails before publication. Older generated configs may contain `test.command: ["true"]`; Shuttle treats that legacy placeholder as skipped. Deliberate dry-run fixtures can set `test.allow_unverified: true` to permit a headless run to continue with an explicitly skipped check. This setting should not be used for production repositories.

Built-in agent presets: `claude`, `codex`, `opencode`, `cursor`. Add any other agent under `workers:` in `shuttle.yaml` and use `--agent <name>` — no code change required. List registered workers with `shuttle workers`. Also: `intake`, `shell`, `exec`, `manual`.

Sharp edge: repo-mutating presets such as `cursor` with `--yolo` should not be used for SDLC read-only stages. The embedded templates mark those stages `readonly: true`; if a local pipeline overlay sets `worker: cursor` on them, that overlay is choosing to give the agent write access.
