# Development

```bash
make help               # list targets
make build              # bin/shuttle
make test-unit          # unit tests (fast; no integration tag)
make test-integration   # CLI pipeline integration tests
make test               # unit + integration
make test-race          # Go tests with the race detector
make lint               # go vet, gofmt, golangci-lint
make verify             # build + lint + Go and UI tests
make ui-test            # dashboard tests
make site-build         # validate and build the static site
make ate-kind-up        # local kind+podman ate cluster for --remote
make ate-kind-smoke     # smoke actor task (needs SMOKE_REPO_URL)
make ate-kind-clean     # remove ate kind cluster and local test state
```

The deterministic workflow evaluation tests live in `internal/eval`; they use fake workers and make no model calls. See the [evaluation guide](evaluation.md) for the fixture and report commands and their current scope.

The architecture overview is in [ARCHITECTURE.md](../ARCHITECTURE.md).
