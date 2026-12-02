# Shuttle product roadmap

Shuttle is a **local AI software factory**: register repos, run DAG pipelines with agent runtimes, record state in SQLite, and ship from GitHub issues to PRs.

This document tracks **product capabilities**, not implementation tasks. Task breakdowns live in `docs/plans/`; design specs in `docs/specs/`.

---

## Shipped

### Pipeline control plane
Local DAG scheduler with stage retries, timeouts, cancel, and human approval gates. Runs are persisted per repo; CLI and localhost HTTP API share the same engine.

### Issue → PR factory
Headless workflow: import a repo, point at a GitHub issue, agent implements, tests run, PR opens. No manual gate in headless mode.

### Repo onboarding
Register a project once via clone (HTTPS/SSH) **or** point at an existing checkout (`--path`, `.`). Auto-scaffold `shuttle.yaml` (test command, PR command, agent presets). Global registry under `SHUTTLE_HOME`.

### Agent runtimes
Built-in CLI adapters for Claude, Codex, Cursor, and OpenCode. Any agent defined in `shuttle.yaml` `workers:` is usable via `--agent`. Run-level `--agent` and `--model`; live progress streaming during runs.

### Developer ergonomics
Dry-run pipelines, per-stage logs, `approve`/`reject` gates, and embedded templates (`pr-factory`, `pr-factory-headless`, `sdlc`, `sdlc-headless`).

### Runs view + recovery
List and compare runs (agent, status, time, issue, stage) via `shuttle runs list` and `GET /v1/runs`. Resume failed/cancelled runs from the earliest failed stage; retry any terminal run against its frozen spec with optional agent/model overrides. Run metadata persists across sessions.

### Smarter PR lifecycle
Deterministic feature branches per run (`shuttle/issue-N` for issues, `shuttle/run-<id>` for specs; spec retries inherit via `parent_run_id`). `implement` prompts pin the branch; post-implement compliance checks the remote ref. Idempotent `shuttle pr open` reuses an existing PR instead of failing on retry. Extended retry preflight warns on dirty tree, leftover branch, and open PR.

### API / CLI run parity
CLI `run` and `POST /v1/runs` share one create-run policy: headless template swap, spec-or-issue, issue body fetch into the run spec, served-repo check, and `outputs_mode` on run JSON. A dashboard can sit on the API without a second set of rules.

### Remote workers (Agent Substrate)
Opt-in `--remote` runs agent stages on sticky Claude actors via ate gRPC Control API + HTTP task API. Local `test` / `open_pr` / gates stay local; no local CLI fallback. Requires a pre-provisioned ate cluster (`ate:` in config); kind+podman helpers under `deploy/ate/kind/` for local verify. Pinned to Substrate v1.0.1 with prebuilt GHCR images, and transient resume failures (HTTP 503 "still resuming", gRPC `RESOURCE_EXHAUSTED` / `ABORTED`) are retried within the stage deadline. See `docs/specs/2026-11-17-ate-remote-workers-design.md` and `docs/specs/2026-11-21-ate-v101-prebuilt-and-retries-design.md`.

### Local web dashboard
Embedded Vite/React UI on `shuttle serve` at `http://127.0.0.1:8080/`: list/detail/logs, create (issue-URL primary; absolute `spec_path` is server-local), resume/retry/approve. Localhost-only and unauthenticated; Node 22+ required to build. Mutations are async by default (see **API / CLI ergonomics**).

### API / CLI ergonomics
Localhost API trust and usability: create always binds the served repo (any non-empty request `cwd` → 400). Create / resume / approve / retry are non-blocking with a single-flight server-owned drive; poll `GET /v1/runs/{id}`, or pass `?wait=1` to block. `GET /v1/runs/{id}/artifacts` (list and get-by-name) is sandboxed like stage logs and shares a list helper with the CLI. OpenAPI for `/v1` is checked in and served at `GET /openapi.yaml`. Spec: `docs/specs/2026-11-30-api-cli-ergonomics-design.md`. Not included: multi-repo serve, job resources, SSE, spec upload, dashboard artifact UI.

### Zero-touch repo discovery
`run --issue` can import a repo on first use. CLI: `--import` / `--no-import`, plus a global `$SHUTTLE_HOME/config.yaml` (`auto_import`, `auto_import_owners`); clones are atomic and authenticate with `GH_TOKEN` / `GITHUB_TOKEN` / `gh auth token`. `shuttle serve` registers its own directory when its `origin` matches the issue's repo (no clone); API requests can disable but never enable auto-import. Spec: `docs/specs/2026-12-01-zero-touch-repo-discovery-design.md`. Not included: API clone-on-create (needs multi-repo serve), scanning for existing checkouts, non-GitHub hosts, SSH clone URLs.

---

## Next

Items are in priority order. Do not start a later item until the one above it has moved to Shipped (or been explicitly re-ranked).

### Multi-repo serve
**Goal:** One `shuttle serve` process serves every repo in the global registry. Run creation names the target repo with a `repo` field; run-scoped routes find the owning repo by run id.

Capabilities in this item:
- One engine and store per registered repo, built at startup. A repo that cannot load (missing path, store failure, shared store) is reported as errored on `GET /v1/repos` and does not stop the others.
- `repo` on `POST /v1/runs`; issue runs use the issue's repo; unknown repo → 404; errored repo → 503.
- Run lookup across repo stores: short ids → 400, ambiguous across repos → 409.
- `GET /v1/runs` merges every ready repo (newest first, same filters), with a `repo` filter.
- The API no longer auto-imports or registers the served directory. `auto_import: true` on a create is rejected with 400.
- Ate client cached per repo and closed on shutdown.

Spec: `docs/specs/2026-12-01-multi-repo-serve-design.md`. Plan: `docs/plans/2026-12-01-multi-repo-serve.md`.

Not included: API clone-on-create (the next item this unblocks), registering repos while the server runs, and dashboard repo selection.

Dogfood before moving to Shipped: serve two imported repos, create runs in each via `repo`, confirm `GET /v1/runs` merges them, and confirm a repo with a deleted path shows as errored.

### Full SDLC pipeline (parked)
**Goal:** Ship the embedded `sdlc` template as a first-class product path: plan → design → implement → test → review → approve → ship.

Implementation is on `main`. **Parked** — dogfood checklist deferred; parked while other items ship. Re-rank explicitly before treating this as Next again.

Capabilities ready:

- `sdlc` and `sdlc-headless` embedded templates with plan, design, implement, test, review, and ship stages.
- Content injection for spec, upstream stage summaries, and review test-log tail, with a 128 KiB cap per injected body.
- Strict output enforcement and non-production ship-command guard for embedded SDLC templates only.
- `--headless -t sdlc` selects `sdlc-headless`; bare `run --issue --headless` remains `pr-factory-headless`.
- Read-only planning/design/review stages use `readonly_worker`; `--agent` applies to implement only and `--model` applies to all agent stages.
- SDLC retry rebuilds from `plan` using the frozen spec and warns that prior artifacts are discarded.

Dogfood checklist before moving to Shipped: run gated SDLC in a real repo with scaffolded `ship.command`, inspect plan/design/implement artifacts, approve `approve_ship`, confirm PR open is idempotent, and optionally run `sdlc-headless` on a throwaway spec.

---

## Future

### API clone-on-create
Let `POST /v1/runs` clone and register an unregistered issue repo, as `run --issue --import` does in the CLI. Unblocked by Multi-repo serve. Needs an allowlist decision for HTTP-triggered clones.

### Team / shared factory
Multi-user registry, auth, and shared run history — beyond single-user local trust boundary.

### Pipeline marketplace
Share and overlay pipeline templates across repos (`pipelines/` today is local-only).

---

## Out of scope (for now)

- Multi-tenant auth / SSO
- Vendor SDKs in core (local agents stay CLI-invoked; remote mode uses ate gRPC + OCI actors)
- Concurrent writers to the same `.shuttle/shuttle.db`

---

## How to use this doc

| Change | Update here |
|--------|-------------|
| Feature shipped on `main` | Move from **Next** → **Shipped** |
| New product idea | Add under **Next** or **Future** as a capability, not a task |
| Ready to build | Write spec in `docs/specs/`, plan in `docs/plans/` |
