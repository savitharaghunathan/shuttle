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
platforms report the backend as unavailable. Shuttle probes whether Bubblewrap
can create the required namespaces before reporting enforcement. If
`local_sandbox: true` is set without a usable backend, Shuttle fails before
creating a run.

With the local sandbox enabled, the filesystem is read-only by default.
Implementation stages can write to their assigned run worktree, private Git
metadata, and their declared artifacts directory. Read-only stages can write
only to their own artifacts directory and run-scoped temporary and home
directories; other run data stays read-only. Shuttle stores logs outside the
worker process. The sandbox mounts only system runtime directories, the
assigned worktree when the stage can edit, the run directory, and the original
repository's Git object database read-only. It does not mount the host home
directory or host Unix sockets. Host environment variables are excluded except
locale and Shuttle's run-scoped variables; `HOME`, `TMPDIR` and `PATH` point to
sandbox locations. Network access is disabled by default; set `network: true`
on a stage when it needs network access.

Without `local_sandbox: true`, `allow_unrestricted: true` runs workers with
the invoking user's permissions. `readonly` controls worker preset arguments
in that mode, but is not an operating-system security boundary.

Sandboxed workers do not inherit host credential files, credential helpers,
SSH-agent sockets, or interactive GitHub CLI state. Worker runtimes that need
those host credentials require unrestricted consent. A sandboxed stage with
`network: true` gets network access only; it does not automatically get host
credentials. Use `branch` or `patch` delivery when no GitHub authentication is
available inside the sandbox.
