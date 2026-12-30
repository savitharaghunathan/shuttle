# Shuttle Architecture

Shuttle is a local-first AI software factory control plane written in Go (`github.com/savitharaghunathan/shuttle`). It resolves specs or GitHub issues, drives DAG pipelines across local CLI agents or remote Agent Substrate (`ate`) actors, persists run state and artifacts in per-repo SQLite databases, and opens idempotent pull requests.

---

## 1. System Overview

Both entrypoints—the Cobra CLI (`shuttle`) and the localhost HTTP server + embedded React dashboard (`shuttle serve` on `127.0.0.1:8080`)—share the same input resolver, DAG engine, worker registry, and SQLite stores.

`shuttle serve` loads every repo in the global registry at startup and builds one engine and one store per repo. Async requests enter the durable global queue at `$SHUTTLE_HOME/queue.db`; leased entries are dispatched under global, repo, and branch concurrency limits. Create requests pick the target repo with `repo` (or the issue's repo), and run-scoped routes find the owning repo by run id across stores. A repo that cannot load is reported as errored on `GET /v1/repos` and does not stop the others. The CLI still drives one engine for its working directory unless an existing run is explicitly queued.

```mermaid
flowchart TB
    subgraph Entrypoints["Entrypoints"]
        CLI["CLI<br/>(cmd/shuttle, internal/cli)"]
        UI["Embedded Web UI<br/>(web/ -> internal/ui)"]
        HTTP["HTTP Server 127.0.0.1:8080<br/>(internal/api + api/openapi.yaml)"]
        UI -->|"REST /v1/*"| HTTP
    end

    subgraph ControlPlane["Control Plane"]
        RI["Run Input & Template Resolver<br/>(internal/runinput, internal/templates)"]
        ENG["Pipeline DAG Engine & Recovery<br/>(internal/pipeline)"]
        WR["Worker Registry<br/>(internal/worker)"]
        QM["Durable Queue Manager<br/>(internal/api)"]
    end

    subgraph State["Local State"]
        GLOBAL["Global Home ~/.shuttle<br/>config.yaml + registry.db + queue.db + repos/<br/>(internal/home, internal/config, internal/registry, internal/queue)"]
        REPOSTORE["Per-Repo State {repo}/.shuttle<br/>shuttle.db + runs/{id}/<br/>(internal/store, internal/artifact)"]
        REPOCFG["Repo Config & Checkout<br/>shuttle.yaml + pipelines/<br/>(internal/config, internal/repo)"]
    end

    subgraph Execution["Stage Workers & External Systems"]
        LOCAL["Local Workers<br/>intake | shell | exec | manual<br/>CLI presets: claude, cursor, codex, opencode"]
        ATE["Remote Worker (--remote)<br/>AteAgent (internal/worker, internal/ate)"]
        SUBSTRATE["Agent Substrate Cluster<br/>gRPC Control :8443 + HTTP Task API :8000"]
        GH["GitHub<br/>go-git HTTPS/SSH + gh CLI<br/>(internal/repo, internal/issue)"]
    end

    CLI --> RI
    HTTP --> RI
    CLI --> ENG
    HTTP -->|"create / resume / approve / retry"| QM
    QM -->|"queue / wait"| GLOBAL
    QM --> ENG

    RI --> GLOBAL
    RI -->|"gh issue view"| GH
    RI --> REPOCFG

    ENG --> REPOSTORE
    ENG --> WR
    ENG -->|"branch preflight & remote verify"| GH

    WR --> LOCAL
    WR --> ATE
    ATE -->|"Ensure / Resume / Suspend<br/>+ RunTask"| SUBSTRATE
    ATE -->|"fetch & checkout branch"| GH
    SUBSTRATE -->|"git push branch"| GH
    LOCAL -->|"git push / shuttle pr open"| GH
```

### Durable API queue

The API creates a run and its stage rows in the selected repository store, then adds a queue entry in the global store. Queue leases and concurrency policy decide when the pipeline engine can drive the run. A `?wait=1` request waits on the same entry; it does not bypass scheduling.

```mermaid
sequenceDiagram
    autonumber
    participant Client
    participant API as internal/api
    participant Queue as $SHUTTLE_HOME/queue.db
    participant Scheduler as Queue manager
    participant Engine as Repo pipeline engine
    participant RunDB as Repo .shuttle/shuttle.db

    Client->>API: POST /v1/runs
    API->>Engine: Resolve input and create run
    Engine->>RunDB: Persist frozen input and pending stages
    API->>Queue: Enqueue repo + run ID + branch
    API-->>Client: 201 with run ID
    Scheduler->>Queue: Claim eligible entry under concurrency limits
    Queue-->>Scheduler: Entry + lease
    Scheduler->>Engine: RunUntilBlockOrDone
    loop Heartbeat while claimed
        Scheduler->>Queue: Extend lease
    end
    Engine->>RunDB: Persist stage and run transitions
    alt Run waits for approval
        Engine-->>Scheduler: blocked
        Scheduler->>Queue: Finish entry as blocked
        Client->>API: POST approve
        API->>Queue: Enqueue the resumed run
    else Run reaches terminal status
        Engine-->>Scheduler: succeeded / failed / cancelled
        Scheduler->>Queue: Finish entry with terminal state
    end
```

### Package Map

| Layer | Packages | Responsibility |
|-------|----------|----------------|
| Entrypoints | `cmd/shuttle`, `internal/cli`, `internal/api`, `internal/ui`, `api` | CLI commands, localhost Chi HTTP server, single-flight background run driver, embedded Vite/React UI, embedded `openapi.yaml`. |
| Input & discovery | `internal/runinput`, `internal/issue`, `internal/repo`, `internal/registry`, `internal/home`, `internal/config` | Template resolution (`--headless` swap), issue URL parsing & `gh` fetch, global `$SHUTTLE_HOME/config.yaml`, SQLite repo registry, atomic `go-git` clone + token auth, `shuttle.yaml` scaffolding & loading. |
| Scheduling | `internal/api`, `internal/queue` | Durable API queue, priority and dependency eligibility, leases, restart recovery, and global/repo/branch concurrency limits. |
| Orchestration | `internal/pipeline`, `internal/templates` | Embedded (`pr-factory`, `sdlc`, `*-headless`) and overlay (`pipelines/*.yaml`) DAG loading, per-run worktrees, verification, delivery, prompt/artifact rendering, and recovery. |
| Persistence | `internal/store`, `internal/artifact` | Per-repo SQLite run, stage, budget, verification, review, and approval records; prefix run-ID resolution; sandboxed artifact and log listing/reading. |
| Workers | `internal/worker`, `internal/ate` | `Worker` interface (`intake`, `shell`, `exec`, `manual`, local CLI presets, optional local sandbox, and `AteAgent` over gRPC + HTTP). |

---

## 2. Storage & Filesystem Layout

Shuttle separates **machine-wide repo discovery** (`$SHUTTLE_HOME`, default `~/.shuttle`) from **per-repository run state** (`<repo>/.shuttle`). Each repository has a single-writer SQLite database (`MaxOpenConns(1)`).

```mermaid
flowchart LR
    subgraph Home["$SHUTTLE_HOME (default ~/.shuttle)"]
        GCFG["config.yaml<br/>auto_import, auto_import_owners"]
        REGDB[("registry.db<br/>repos(owner, name, remote_url, local_path)")]
        QDB[("queue.db<br/>entries | dependencies | leases")]
        CLONES["repos/{owner}/{name}/<br/>default clone checkouts<br/>repos/.tmp/clone-* (atomic staging)"]
    end

    subgraph Repo["Registered Target Repository ({local_path})"]
        SYAML["shuttle.yaml<br/>workers, test, open_pr, ship, ate"]
        OVL["pipelines/*.yaml<br/>optional local overlays"]
        subgraph WorkRoot[".shuttle/ (work_root)"]
                RUNDB[("shuttle.db<br/>runs | stage_runs | budgets | worker_attempts<br/>verification_results | review_results | approvals")]
            subgraph RunDir["runs/{run-id}/"]
                SPEC["inputs/spec.md (frozen spec)"]
                ART["artifacts/spec<br/>artifacts/{stage-id}/summary"]
                LOGS["logs/{stage-id}.log"]
                APPR["approvals/{stage-id}.md"]
                REC[".recovery/{timestamp}/<br/>archived logs & artifacts on resume/repair"]
            end
        end
    end

    REGDB -.->|"Lookup(owner, name)<br/>case-insensitive"| Repo
    CLONES -.->|"default local_path"| Repo
    QDB -.->|"repo + run ID"| RUNDB
```

---

## 3. Issue-to-PR Execution & Zero-Touch Discovery

When triggered with `--issue` (CLI) or `issue_url` (`POST /v1/runs`), `runinput.ResolveInput` resolves the repository in `registry.db`, optionally invokes the caller's `AutoImport` hook on `ErrNotFound`, freezes the fetched issue into `inputs/spec.md`, and hands execution to `pipeline.Engine`.

- **CLI auto-import** can atomically clone (`GH_TOKEN` → `GITHUB_TOKEN` → `gh auth token` → anonymous) into `repos/.tmp/clone-*`, rename into `repos/<owner>/<name>`, scaffold `shuttle.yaml`, and register.
- **API (`shuttle serve`)** never clones and never registers repos. An issue for an unregistered repo returns 400 with an import hint. `auto_import: true` on a create request is rejected with 400.

```mermaid
sequenceDiagram
    autonumber
    actor Caller as User / Web UI
    participant Entry as CLI or HTTP API
    participant RI as runinput.ResolveInput
    participant Reg as registry.db
    participant Repo as internal/repo + GitHub
    participant Eng as pipeline.Engine
    participant DB as .shuttle/shuttle.db
    participant WT as Run worktree
    participant W as Worker (Agent / Shell)

    Caller->>Entry: shuttle run --issue URL [--import]  /  POST /v1/runs
    Entry->>RI: ResolveInput(issueURL, LookupRepo, AutoImport)
    RI->>Reg: Lookup(owner, name)
    alt Repo not registered (ErrNotFound)
        RI->>Entry: AutoImport(ctx, owner, name)
        Note over Entry,Repo: CLI only: check --no-import / --import / config.yaml + allowlist,<br/>atomic go-git clone + scaffold shuttle.yaml<br/>API never reaches this branch (unregistered repo → 400 with import hint)
        Entry->>Repo: Import & Upsert
        Repo->>Reg: Upsert(owner, name, local_path)
        Entry-->>RI: local_path
    end
    RI->>Repo: gh issue view {N} --json title,body
    RI-->>Entry: Resolved{CWD, SpecContent, IssueRef}

    Entry->>Eng: Start(StartParams)
    Eng->>DB: CreateRun + CreateStageRuns + write inputs/spec.md
    Eng->>WT: Pin base SHA and create isolated worktree
    loop Topological DAG loop while stages ready
        Eng->>DB: Stage -> running
        Eng->>W: Execute in run worktree{Prompt, ArtifactBodies, Branch, ...}
        W-->>Eng: Result{Status, Summary} + logs/{stage}.log
        alt Stage == implement
            Eng->>Repo: Verify candidate branch and commit evidence
        end
        Eng->>DB: Persist artifacts/{stage}/summary + Stage status
    end
    Eng->>WT: Verify candidate SHA before checks and delivery
    alt Manual gate (approve_pr / approve_ship)
        Eng->>DB: Stage -> waiting_approval, Run -> blocked
        Caller->>Entry: shuttle approve {run-id}  /  POST /v1/runs/{id}/approve
        Entry->>Eng: ApproveDecision + Drive
    end
    Eng->>W: Execute open_pr / ship ("shuttle pr open")
    W->>Repo: gh pr list (idempotent) -> gh pr create
    Repo-->>Eng: Delivered PR head SHA
    Eng->>DB: Persist delivered SHA and succeed only on match
```

### Candidate evidence and delivery

The candidate commit is the join key for verification, approval, and delivery. A changed or dirty candidate invalidates earlier evidence; delivery checks the candidate again and records the delivered PR head.

```mermaid
flowchart LR
    BASE["Pinned base SHA"] --> WT["Per-run worktree"]
    WT --> AGENT["Implement / repair"]
    AGENT --> CAND["Candidate SHA"]
    BASE --> BASECHECK["Optional baseline checks"]
    CAND --> CHECK["Named candidate checks"]
    BASECHECK --> CLASSIFY["Verification evidence"]
    CHECK --> CLASSIFY
    CAND --> DIFF["Exact base-to-candidate diff"]
    CLASSIFY --> REVIEW["Review and bounded repair"]
    DIFF --> REVIEW
    REVIEW --> GATE{"Human gate, when configured"}
    GATE --> RECHECK["Recheck candidate SHA"]
    RECHECK --> DELIVER["PR, branch, or patch"]
    DELIVER --> HEAD["Persist delivered SHA / artifact"]
```

---

## 4. Built-in Pipeline DAGs & Artifact Flow

Shuttle embeds two primary workflows (`internal/templates/`) plus their `-headless` counterparts (which omit the `manual` gate stage):

1. **`pr-factory` / `pr-factory-headless`** — fast single-agent path from spec or issue to PR.
2. **`sdlc` / `sdlc-headless`** — multi-stage path where upstream deliverables (`outputs: [summary]`, capped at 128 KiB per injected body) are inlined directly into downstream prompts via `{{.ArtifactBodies.<stage>}}`. Read-only stages (`readonly: true`) use `readonly_worker` and strip `--yolo`.

```mermaid
flowchart LR
    subgraph PRFactory["pr-factory (fast path)"]
        direction LR
        P_SPEC[("inputs/spec.md")] --> P_IN["intake<br/>(worker: intake)"]
        P_IN -->|"artifacts/spec"| P_IMP["implement<br/>(agent, mutating)<br/>branch: shuttle/issue-N"]
        P_IMP -->|"git push + summary"| P_TEST["test<br/>(worker: shell)"]
        P_TEST --> P_GATE{"approve_pr<br/>(worker: manual)<br/>omitted in -headless"}
        P_GATE --> P_PR["open_pr<br/>(worker: shell)<br/>shuttle pr open"]
    end

    subgraph SDLC["sdlc (plan -> design -> implement -> test -> review -> ship)"]
        direction LR
        S_SPEC[("inputs/spec.md")] --> S_PLAN["plan<br/>(agent, readonly)"]
        S_PLAN -->|"ArtifactBodies.plan"| S_DES["design<br/>(agent, readonly)"]
        S_DES -->|"ArtifactBodies.design"| S_IMP["implement<br/>(agent, mutating)<br/>branch: shuttle/issue-N"]
        S_IMP -->|"git push + summary"| S_TEST["test<br/>(worker: shell)"]
        S_IMP -.->|"ArtifactBodies.implement"| S_REV
        S_TEST -->|"test output + candidate evidence"| S_REV["review<br/>(agent, readonly; optional bounded repair)"]
        S_REV --> S_GATE{"approve_ship<br/>(worker: manual)<br/>omitted in -headless"}
        S_GATE --> S_SHIP["ship<br/>(worker: shell)<br/>shuttle pr open"]
    end
```

For SDLC runs, `review_repair.enabled` adds a structured review contract over the frozen task, implementation summary, exact base-to-candidate diff, and persisted verification evidence. Diff input is capped at 128 KiB; a missing or truncated diff cannot pass automatically. A `request_changes` verdict may reset implement, test, and review for up to two repair cycles. Prior stage artifacts are archived and the changed candidate must pass checks again. Invalid output, repeated findings, and exhausted repairs wait for a human. Automated review never approves the separate `approve_ship` gate.

---

## 5. Run & Stage State Machines

Run state and stage state are persisted in `<repo>/.shuttle/shuttle.db` (`internal/store`).

- **`shuttle resume <run-id>`** operates on `failed` or `cancelled` runs in place: failed/cancelled stages reset to `pending`, their prior logs and artifacts move to `.recovery/<timestamp>/`, and completed upstream stages are kept.
- **`shuttle retry <run-id>`** creates a **new** run (`parent_run_id` set) from the frozen `inputs/spec.md`, reusing the root run's branch.

```mermaid
stateDiagram-v2
    direction LR
    [*] --> pending: Start / Retry
    pending --> running: Drive begins
    running --> blocked: Stage enters waiting_approval
    blocked --> running: Approve
    blocked --> failed: Reject
    running --> succeeded: All stages succeeded / skipped
    running --> failed: Stage failed (retries exhausted)
    running --> cancelled: Cancel / ctx cancelled
    failed --> running: Resume (archives reset stages to .recovery/)
    cancelled --> running: Resume
    failed --> pending: Retry (spawns child run from frozen spec.md)
    succeeded --> pending: Retry --force (spawns child run)
```

### Stage Lifecycle (`stage_runs.status`)

```mermaid
stateDiagram-v2
    direction LR
    [*] --> pending
    pending --> ready: Upstream dependencies succeeded
    pending --> skipped: Condition false / upstream skipped
    ready --> running: Worker dispatched
    ready --> waiting_approval: worker == manual
    waiting_approval --> succeeded: Approve
    waiting_approval --> rejected: Reject
    running --> succeeded: Exit 0 & outputs + branch verified
    running --> running: Retry attempt (2s backoff)
    running --> failed: Retries exhausted or compliance error
    running --> cancelled: Run cancelled
```

### Verification and Run Budgets

Named verification checks persist their command, base/candidate SHA, duration, outcome, exit status, and log reference. Optional baseline comparison distinguishes pre-existing failures from new regressions. The run store also records cumulative worker active time, invocation and repair counts, approval wait, and reported usage; approval time does not count as active execution. Workers without supported usage reporting leave cost explicitly unknown.

---

## 6. Local Worker Isolation

When `local_sandbox: true` is enabled, local subprocesses run under the Bubblewrap backend on supported Linux systems. The sandbox receives only the assigned worktree, run-scoped paths, and system runtime files it needs. Mutating stages can write to their assigned worktree; read-only stages cannot. Network access is disabled unless the stage opts in. The host home directory, credential files, and Unix sockets are not mounted. If the requested backend is unavailable, Shuttle fails before creating the run.

Without sandbox enforcement, a worker runs as the invoking user only when the configuration explicitly allows unrestricted execution. Prompt-level `readonly` by itself is not an operating-system boundary.

```mermaid
flowchart LR
    ENG["Pipeline engine"] --> REQ["Stage request<br/>read-only? network?"]
    REQ --> POLICY{"local_sandbox enabled?"}
    POLICY -->|"yes; backend available"| BWRAP["Bubblewrap process"]
    POLICY -->|"yes; backend unavailable"| FAIL["Fail before run creation"]
    POLICY -->|"no; unrestricted consent"| HOST["Local process as invoking user"]
    BWRAP --> FS["System runtime files<br/>read-only"]
    BWRAP --> OUT["Run logs and artifacts<br/>writable"]
    BWRAP --> WT["Assigned worktree<br/>writable only for mutating stages"]
    BWRAP --> NET["Network disabled by default"]
```

See [Local worker permissions](guides/local-worker-permissions.md) for the effective configuration and platform details.

## 7. Remote Worker Mode (`--remote` / Agent Substrate)

With `--remote` (or `"remote": true` on `POST /v1/runs`), Shuttle keeps orchestration, SQLite state, `test`, gates, and `open_pr` / `ship` on the local machine, while replacing the `claude` agent worker with `worker.AteAgent` (`internal/ate`). Each `(owner, repo, agent)` tuple maps to a sticky actor in the configured `atespace`.

```mermaid
sequenceDiagram
    autonumber
    participant Eng as pipeline.Engine (Local)
    participant Ate as worker.AteAgent (Local)
    participant Ctrl as ate Control API (gRPC :8443)
    participant SubstrateActor as Sticky Claude Actor (HTTP :8000)
    participant Origin as GitHub Remote (origin)
    participant LocalGit as Local Checkout ({repo})

    Eng->>Ate: Execute(stage, prompt, branch, repoURL, readOnly)
    Ate->>Ctrl: EnsureActor(atespace, actorName, actorTemplate)
    loop Backoff on 503 / RESOURCE_EXHAUSTED / ABORTED
        Ate->>Ctrl: ResumeActor(atespace, actorName)
    end
    Ate->>SubstrateActor: POST task (prompt, model, branch, repoURL, readOnly)
    SubstrateActor->>Origin: clone/fetch + commit & push branch (when !readOnly)
    SubstrateActor-->>Ate: Stream output -> logs/{stage}.log + TaskResponse{Summary}
    Ate->>Origin: git fetch origin {branch}
    Ate->>LocalGit: Checkout {branch} for downstream local stages
    Ate->>Ctrl: SuspendActor(atespace, actorName)
    Ate-->>Eng: Result{StatusSucceeded, Summary}
    Eng->>LocalGit: Run local shell stage (test -> approve -> shuttle pr open)
```
