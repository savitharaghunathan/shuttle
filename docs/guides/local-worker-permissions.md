# Local worker permissions

Local workers are child processes. Git worktrees isolate tracked changes, but
do not by themselves restrict filesystem, environment, or network access.
Treat repository configuration, issue text, and generated code as untrusted
input: each can influence commands a worker runs.

`shuttle workers --capabilities` reports available enforcement and the
effective configuration. Shuttle requires explicit consent for local worker
execution. Set `local_sandbox: true` to require OS enforcement, or
`allow_unrestricted: true` to permit workers to run with the invoking user's
permissions. The sandbox setting takes precedence. Use only a trusted, local
`shuttle.yaml`; its commands run as the current user, so an unreviewed
repository config is not consent to execute code.

Local sandbox enforcement currently uses Bubblewrap (`bwrap`) on Linux. Other
platforms report the backend as unavailable. If `local_sandbox: true` is set
without an available backend, Shuttle fails before creating a run.

With the local sandbox enabled, the filesystem is read-only by default.
Implementation stages can write to their assigned run worktree and the run
directory. Read-only stages can write only to the run directory for logs and
declared artifacts. Host environment variables are excluded except for a
small runtime set (`PATH`, `HOME`, locale and temporary-directory variables)
and Shuttle's run-scoped variables. Network access is disabled by default;
set `network: true` on a stage when it needs network access.

Without `local_sandbox: true`, `allow_unrestricted: true` runs workers with
the invoking user's permissions. `readonly` controls worker preset arguments
in that mode, but is not an operating-system security boundary.
