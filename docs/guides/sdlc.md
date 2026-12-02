# Full SDLC (plan → PR)

Use SDLC for larger work that benefits from separate planning, design, implementation, test, and review stages:

```bash
shuttle run -t sdlc --spec specs/feature.md
shuttle run -t sdlc --issue https://github.com/org/repo/issues/42
shuttle run -t sdlc --spec specs/feature.md --headless
```

`sdlc` runs `plan` → `design` → `implement` → `test` → `review` → `approve_ship` → `ship`. `sdlc-headless` skips `approve_ship`; `--headless -t sdlc` selects `sdlc-headless`. Bare `run --issue --headless` still selects `pr-factory-headless`, not SDLC. `--headless` on a template with no headless variant (for example a local overlay) is an error rather than a silent gated run.

`pr-factory` is the fast issue-to-PR path: intake, implement, test, and open a PR. `sdlc` is the fuller factory path: it injects the spec or issue body into `plan`, injects upstream artifact content into each later prompt, and persists stage outputs under `.shuttle/runs/<run-id>/artifacts/<stage-id>/summary`. Prompts receive artifact **content**, not just artifact paths, so stdout-only agents can participate. Each injected artifact body is capped at 128 KiB.

Headless SDLC is higher risk than headless `pr-factory`: `review` receives the implement summary plus the tail of `logs/test.log`, but review is advisory and does **not** block `ship`. Use headless SDLC only for trusted automated paths; gated SDLC lets you inspect artifacts before `approve_ship`.

SDLC has four agent stages (`plan`, `design`, `implement`, `review`), so expect roughly 4× agent invocation cost and longer wall time. `--model` applies to every agent stage. `--agent` applies only to `implement`; read-only stages use `readonly_worker` (default: `default_worker`) unless a local pipeline explicitly sets a worker. Readonly stages drop `--yolo` from the worker argv.

Retrying an SDLC run starts a new run from the frozen `inputs/spec.md` and discards prior plan/design/implement artifacts, rebuilding the chain from `plan`; the CLI prints a stderr hint for SDLC retries. Concurrent runs on the same issue are especially risky for SDLC because multiple four-stage runs may compete on the same `shuttle/issue-N` branch.

Issues remain untrusted input. SDLC exposes issue text to four agent stages, so use `--issue -t sdlc` only with trusted issues and repos.

Before approving `approve_ship`, read what the agents produced: see [Gates](runs.md#gates).
