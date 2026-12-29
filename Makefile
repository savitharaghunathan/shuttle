# shuttle — local AI software factory
#
#   make help              show targets
#   make build             compile bin/shuttle
#   make ui-build          build web UI assets
#   make test-unit         fast unit tests (no integration tag)
#   make test-integration  CLI pipeline integration tests
#   make test              unit + integration
#   make lint              go vet, gofmt, golangci-lint
#   make ui-test           Vitest for web/
#   make verify            build + lint + test + ui-test
#   make serve-test-app    serve API from SHUTTLE_TEST_APP (~/local_dev/test)
#   make smoke-test-app    API recovery smoke (server must be running)
#   make ate-kind-clean    tear down kind+podman ate test cluster/state

SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

MODULE   := github.com/savitharaghunathan/shuttle
CMD      := ./cmd/shuttle
BIN      := bin/shuttle
GO       ?= go
GOFLAGS  ?=
NODE     ?= node
NPM      ?= npm
GOPATH_BIN := $(shell $(GO) env GOPATH)/bin
GOLANGCI_LINT ?= $(shell command -v golangci-lint 2>/dev/null || echo $(GOPATH_BIN)/golangci-lint)
TEST_PKGS := ./...
SHUTTLE_TEST_APP ?= $(HOME)/local_dev/test
TEST_APP_SCRIPTS := examples/scripts

.PHONY: help build install run clean site-build site-preview \
        ui-build ui-test check-node \
        lint test test-unit test-integration test-race verify \
        serve-test-app smoke-test-app \
        ate-kind-up ate-kind-down ate-kind-clean ate-kind-smoke ate-kind-port-forward ate-kind-build-images

.DEFAULT_GOAL := help

help: ## show this help
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make [target]\n\nTargets:\n"} \
		/^[a-zA-Z0-9_.-]+:.*##/ {printf "  %-22s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ui-build ## build UI assets then bin/shuttle (requires Node)
	@mkdir -p bin
	$(GO) build $(GOFLAGS) -o $(BIN) $(CMD)
	@echo "built $(BIN)"

check-node: ## require Node/npm for UI
	@command -v $(NODE) >/dev/null || { echo "node required for UI build; install Node 22+"; exit 1; }
	@command -v $(NPM) >/dev/null || { echo "npm required for UI build"; exit 1; }

ui-build: check-node ## build web/ into internal/ui/dist
	@if [ ! -f web/package.json ]; then echo "web/package.json missing"; exit 1; fi
	cd web && $(NPM) ci && $(NPM) run build
	rm -rf internal/ui/dist
	mkdir -p internal/ui/dist
	cp -R web/dist/. internal/ui/dist/

ui-test: check-node ## run Vitest for web/
	@if [ ! -f web/package.json ]; then echo "web/package.json missing"; exit 1; fi
	cd web && $(NPM) ci && $(NPM) test

install: build ## install shuttle to $$GOBIN or $$GOPATH/bin
	$(GO) install $(GOFLAGS) $(CMD)

run: build ## run shuttle (pass ARGS="workers", etc.)
	./$(BIN) $(ARGS)

clean: ## remove build artifacts
	rm -rf bin/
	$(GO) clean -testcache

site-build: ## validate and build the public project website
	node site/build.mjs

site-preview: site-build ## build and serve the public project website on :4173
	python3 -m http.server 4173 --directory site/dist

test-unit: ## unit tests only (excludes //go:build integration)
	$(GO) test $(GOFLAGS) -count=1 $(TEST_PKGS)

test-integration: ## integration tests (CLI pipelines; requires repo checkout)
	$(GO) test $(GOFLAGS) -count=1 -tags=integration ./internal/cli/...

test: test-unit test-integration ## unit + integration tests

test-race: ## unit tests with -race
	$(GO) test $(GOFLAGS) -race -count=1 $(TEST_PKGS)

lint: ## go vet, gofmt, and golangci-lint
	$(GO) vet ./...
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)
	@test -x "$(GOLANGCI_LINT)" || { \
		echo "golangci-lint not found; install: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.1.6"; \
		exit 1; \
	}
	"$(GOLANGCI_LINT)" run ./...

verify: build lint test ui-test ## build, lint, go tests, UI tests

serve-test-app: build ## serve API from SHUTTLE_TEST_APP checkout (port 8080)
	SHUTTLE_TEST_APP="$(SHUTTLE_TEST_APP)" SHUTTLE_BIN="$(CURDIR)/$(BIN)" \
		$(TEST_APP_SCRIPTS)/serve-test-app.sh

smoke-test-app: build ## API recovery smoke; run serve-test-app in another terminal first
	SHUTTLE_TEST_APP="$(SHUTTLE_TEST_APP)" SHUTTLE_BIN="$(CURDIR)/$(BIN)" \
		ISSUE_URL="$(ISSUE_URL)" TEMPLATE="$(TEMPLATE)" AGENT="$(AGENT)" \
		$(TEST_APP_SCRIPTS)/smoke-test-app.sh

ATE_KIND := deploy/ate/kind

ate-kind-up: ## kind+podman cluster, ate-system, actor images/templates
	$(ATE_KIND)/up.sh

ate-kind-down: ## tear down kind cluster + local registry
	$(ATE_KIND)/down.sh

ate-kind-clean: ## remove ate kind cluster, registry, shims, generated files
	$(ATE_KIND)/clean.sh

ate-kind-build-images: ## podman build/push Containerfiles to kind registry
	$(ATE_KIND)/build-images.sh

ate-kind-smoke: ## resume smoke actor + POST /v1/tasks (needs SMOKE_REPO_URL or smoke.env)
	$(ATE_KIND)/smoke.sh

ate-kind-port-forward: ## API :8443 + actor proxy :8000 (Ctrl-C to stop)
	$(ATE_KIND)/port-forward.sh
