# Development

```bash
make help               # list targets
make build              # bin/shuttle
make test-unit          # unit tests (fast; no integration tag)
make test-integration   # CLI pipeline integration tests
make test               # unit + integration
make verify             # build + test
make ate-kind-up        # local kind+podman ate cluster for --remote
make ate-kind-smoke     # smoke actor task (needs SMOKE_REPO_URL)
make ate-kind-clean     # remove ate kind cluster and local test state
```

The architecture overview is in [ARCHITECTURE.md](../ARCHITECTURE.md).
