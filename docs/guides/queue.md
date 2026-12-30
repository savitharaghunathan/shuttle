# Durable queue

`shuttle serve` queues API-created runs in `$SHUTTLE_HOME/queue.db`. The queue schedules work across the registered repositories. Run state, stage state, logs, and artifacts remain in each repository's `.shuttle` work root.

The default limits are four active runs across the server, one per repository, and one per target branch. Change them when starting the server:

```bash
shuttle serve \
  --queue-global-limit 4 \
  --queue-repo-limit 1 \
  --queue-branch-limit 1
```

API create, retry, resume, and approval requests use the queue. They return without waiting for the worker stages by default. Poll the run endpoint, or pass `?wait=1` to wait for a gate or terminal status. The synchronous CLI run path remains available.

## Inspect and control the queue

```bash
shuttle queue list
shuttle queue pause
shuttle queue resume
shuttle queue drain
```

`list` shows queue state, repository, run ID, priority, and the last error. `pause` stops new claims while current work continues. `resume` allows claims again. `drain` pauses claims and waits for claimed entries to finish; it leaves the queue paused afterward.

```mermaid
stateDiagram-v2
    [*] --> queued: API create / enqueue
    queued --> claimed: dependencies done + capacity available
    claimed --> done: run succeeded
    claimed --> blocked: run waits for approval
    claimed --> failed: run failed
    claimed --> cancelled: run cancelled
    queued --> failed: dependency failed or cancelled
    blocked --> queued: approval resumes run
    claimed --> queued: lease expires; recovery reclaims entry
```

Queue endpoints are available to local API clients:

| Method and path | Action |
|---|---|
| `GET /v1/queue` | List entries and pause state |
| `POST /v1/queue/pause` | Stop new claims |
| `POST /v1/queue/resume` | Allow claims |
| `POST /v1/queue/drain` | Pause and wait for active entries |
| `POST /v1/queue/{id}/cancel` | Cancel a waiting entry |
| `POST /v1/queue/{id}/dependencies` | Make an entry wait for another queue ID |

See the complete request and response shapes in [`api/openapi.yaml`](../../api/openapi.yaml).

## Queue an existing run

The CLI can place an already-created pending or running run in the server queue. The repo must be registered, and the run must belong to it:

```bash
shuttle queue enqueue acme/widget 7b5143f2 --priority 10
shuttle queue enqueue acme/widget 7b5143f2 --depends-on 12,13
```

Higher priority entries run first; entries at equal priority are ordered FIFO. Dependencies use queue entry IDs, not run IDs. An entry becomes eligible after its dependencies finish successfully. API-created runs are queued automatically and do not need this command.

## Restart behavior

Queue entries are durable. The server records ownership with leases and heartbeats; after restart, expired work is reconciled with the run store and normal pipeline recovery. Blocked approval runs remain blocked, and delivery is not replayed just because a queue lease expired. Inspect both `shuttle queue list` and `shuttle status <run-id>` when investigating a recovered entry.

The queue is a local single-user scheduler. It does not add authentication to the localhost API or support multiple writers to one repository database.
