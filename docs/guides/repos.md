# Repos and auto-import

Register a GitHub repo once. Shuttle writes a starter `shuttle.yaml` if missing.

```bash
# Clone into ~/.shuttle/repos/<owner>/<name> (default)
shuttle import repo https://github.com/org/repo
shuttle import repo git@github.com:org/repo.git   # SSH also supported
shuttle import repo org/repo                      # shorthand, uses HTTPS

# Register an existing checkout (no clone)
shuttle import repo --path /path/to/checkout org/repo
shuttle import repo --path /path/to/checkout      # owner/name from git origin
cd /path/to/checkout && shuttle import repo .

shuttle repos list
```

Global state lives in `SHUTTLE_HOME` (default `~/.shuttle`):

```
~/.shuttle/
  registry.db              # imported repo index (path may be outside this tree)
  repos/<owner>/<name>/    # default clone location when --path / . is not used
```

## Auto-import (opt-in)

By default `run --issue` requires the repo to be imported first. `--import` on one run clones it, scaffolds `shuttle.yaml`, and registers it before the run:

```bash
shuttle run --issue https://github.com/org/repo/issues/42 --import
```

- Persistent default: `auto_import: true` and `auto_import_owners: [org]` in `~/.shuttle/config.yaml` (`"*"` allows any owner). `--no-import` forces it off for one run. `--import` and `--no-import` are mutually exclusive, and `--import` requires `--issue`.
- `--import` bypasses `auto_import_owners`. A cloned repo's `shuttle.yaml` defines commands Shuttle runs, so only allowlist owners you trust.
- Clone credentials: `GH_TOKEN`, `GITHUB_TOKEN`, `gh auth token`, or anonymous. Tokens go only to `github.com` over HTTPS and are never logged or stored in the checkout.
- Clones are atomic. An existing directory that is not a git repo is left untouched.
- `shuttle serve` never clones or registers repos.
