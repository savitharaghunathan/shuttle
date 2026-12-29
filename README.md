# shuttle

![Shuttle orbit symbol](site/shuttle-symbol.svg)

Shuttle is a local AI software factory control plane. It runs DAG pipelines with agent runtimes, records each run in SQLite, and opens PRs from GitHub issues.

Docs: [Architecture](docs/ARCHITECTURE.md) · [Roadmap](docs/ROADMAP.md) · [Specs & Plans](docs/README.md)

Website: [savitharaghunathan.github.io/shuttle](https://savitharaghunathan.github.io/shuttle/)

The website wordmark uses Poppins ExtraBold, licensed under the [SIL Open Font License 1.1](site/OFL-Poppins.txt). The shuttle orbit symbol is original project artwork.

## Install

Requires Go, and Node 22+ for the embedded dashboard assets.

```bash
make build    # or: go build -o bin/shuttle ./cmd/shuttle
```

## Quick start (issue → PR)

```bash
# One-time per repo
shuttle import repo https://github.com/org/repo

# Headless run from an issue
shuttle run --issue https://github.com/org/repo/issues/42 \
            --agent cursor \
            --model claude-4-sonnet \
            --headless
```

Imported repos live under `~/.shuttle/repos/<owner>/<name>` by default, or at any path you register with `--path` / `.`. Shuttle scaffolds `shuttle.yaml` on import (test command, `open_pr`, agent presets). Edit that file once per repo if needed.

Shuttle records named verification checks and their results against pinned commits. Optional run budgets bound active execution, worker calls, repairs, and reported cost. Full SDLC runs can also opt into a bounded review-and-repair loop; it keeps a separate human delivery gate. See the [configuration guide](docs/guides/configuration.md).

## Guides

- [Repos and auto-import](docs/guides/repos.md)
- [Configuration](docs/guides/configuration.md)
- [Runs, gates, and recovery](docs/guides/runs.md)
- [Full SDLC](docs/guides/sdlc.md)
- [Branches and PRs](docs/guides/branches-and-prs.md)
- [Remote workers](docs/guides/remote-workers.md)
- [HTTP API](docs/guides/http-api.md)
- [Development](docs/guides/development.md)
- [Project website](docs/guides/website.md)

## Trust boundary

Workers execute with the invoking user's privileges. Agent presets invoke local CLIs (`claude`, `cursor-agent`, etc.). Issue descriptions and spec files are untrusted prompt content; Shuttle bounds their size but cannot reliably neutralize prompt injection. Review pipeline YAML and `shuttle.yaml` before running, and enable `local_sandbox` where a supported sandbox is available.
