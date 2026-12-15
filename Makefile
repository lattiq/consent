.PHONY: help install build dev run debug test format lint check fix clean version patch minor major release-version \
	openapi-lint api-test quickstart quickstart-down frontend-install frontend-check web-test console-test content-check fixture sdk-test bench docker helm-lint

GO ?= go
# The server is the Go module in backend/. Go commands run there with -C.
BE := $(GO) -C backend
TOOL = $(BE) tool -modfile=tools/tools.mod
BINARY_NAME ?= consent
REDOCLY := @redocly/cli@1.34
BRU ?= npx --yes @usebruno/cli@4.2.1
BRU_ARGS ?=

# Version management
CURRENT_VERSION := $(shell git describe --tags --exact-match 2>/dev/null || git describe --tags 2>/dev/null || echo "v0.0.0")
GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
GIT_BRANCH := $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")
LDFLAGS := -X main.version=$(CURRENT_VERSION) -X main.commit=$(GIT_COMMIT)

help: ## Show available commands
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

install: ## Install dev tools (golangci-lint, goimports, delve)
	$(BE) get -tool -modfile=tools/tools.mod github.com/golangci/golangci-lint/v2/cmd/golangci-lint
	$(BE) get -tool -modfile=tools/tools.mod golang.org/x/tools/cmd/goimports
	$(BE) get -tool -modfile=tools/tools.mod github.com/go-delve/delve/cmd/dlv

build: ## Build the binary
	$(BE) build -ldflags "$(LDFLAGS)" -o ../bin/$(BINARY_NAME) ./cmd/$(BINARY_NAME)

dev: ## Run in development mode
	$(BE) run -ldflags "$(LDFLAGS)" ./cmd/$(BINARY_NAME)

run: dev ## Alias for dev

debug: ## Debug with Delve: headless on :2345, env from direnv/.env, attach from any IDE
	$(TOOL) dlv debug ./cmd/$(BINARY_NAME) --headless --listen=127.0.0.1:2345 --api-version=2 --accept-multiclient

test: ## Vet and run tests with the race detector
	$(BE) vet ./...
	$(BE) test -race ./...

format: ## Format code and organize imports
	$(TOOL) goimports -w .
	$(BE) fmt ./...

lint: ## Run linters (golangci-lint), including the Go SDK module
	$(TOOL) golangci-lint run
	cd sdk/go && $(shell $(TOOL) -n golangci-lint) run -c ../../backend/.golangci.yml

check: lint test ## Run all checks (lint + test)

fix: ## Auto-fix all fixable issues
	$(TOOL) goimports -w .
	$(BE) fmt ./...
	$(TOOL) golangci-lint run --fix
	$(BE) mod tidy
	$(BE) mod tidy -modfile=tools/tools.mod

clean: ## Clean build artifacts
	rm -rf bin/
	$(BE) clean ./...

version: ## Show current version
	@echo "Current version: $(CURRENT_VERSION)"
	@echo "Git commit: $(GIT_COMMIT)"
	@echo "Git branch: $(GIT_BRANCH)"

release-version:
	@if [ -z "$(VERSION)" ]; then echo "VERSION is required"; exit 1; fi
	@echo "New version: $(VERSION)"
	@git tag -a "$(VERSION)" -m "Release $(VERSION)"
	@echo "Run 'git push --tags' to publish"

patch: ## Bump patch version and create tag
	@CURRENT_TAG=$$(git describe --tags --abbrev=0 2>/dev/null || echo "v0.0.0"); \
	echo "Current version: $$CURRENT_TAG"; \
	if [ "$$CURRENT_TAG" = "v0.0.0" ]; then \
		NEW_VERSION="v0.0.1"; \
	else \
		PATCH=$$(echo $$CURRENT_TAG | sed 's/v[0-9]*\.[0-9]*\.\([0-9]*\)/\1/'); \
		MAJOR_MINOR=$$(echo $$CURRENT_TAG | sed 's/\(v[0-9]*\.[0-9]*\)\.[0-9]*/\1/'); \
		NEW_VERSION="$$MAJOR_MINOR.$$(expr $$PATCH + 1)"; \
	fi; \
	$(MAKE) release-version VERSION=$$NEW_VERSION

minor: ## Bump minor version and create tag
	@CURRENT_TAG=$$(git describe --tags --abbrev=0 2>/dev/null || echo "v0.0.0"); \
	echo "Current version: $$CURRENT_TAG"; \
	if [ "$$CURRENT_TAG" = "v0.0.0" ]; then \
		NEW_VERSION="v0.1.0"; \
	else \
		MAJOR=$$(echo $$CURRENT_TAG | sed 's/v\([0-9]*\)\.[0-9]*\.[0-9]*/\1/'); \
		MINOR=$$(echo $$CURRENT_TAG | sed 's/v[0-9]*\.\([0-9]*\)\.[0-9]*/\1/'); \
		NEW_VERSION="v$$MAJOR.$$(expr $$MINOR + 1).0"; \
	fi; \
	$(MAKE) release-version VERSION=$$NEW_VERSION

major: ## Bump major version and create tag
	@CURRENT_TAG=$$(git describe --tags --abbrev=0 2>/dev/null || echo "v0.0.0"); \
	echo "Current version: $$CURRENT_TAG"; \
	if [ "$$CURRENT_TAG" = "v0.0.0" ]; then \
		NEW_VERSION="v1.0.0"; \
	else \
		MAJOR=$$(echo $$CURRENT_TAG | sed 's/v\([0-9]*\)\.[0-9]*\.[0-9]*/\1/'); \
		NEW_VERSION="v$$(expr $$MAJOR + 1).0.0"; \
	fi; \
	$(MAKE) release-version VERSION=$$NEW_VERSION

# Project targets

openapi-lint: ## Lint api/openapi.yaml
	npx --yes $(REDOCLY) lint api/openapi.yaml

api-test: ## Run the Bruno collection against a running server (see api/bruno)
	cd api/bruno && $(BRU) run --env local $(BRU_ARGS)

quickstart: ## Start a local server with the API reference in Docker (http://127.0.0.1:8080/docs)
	docker compose -f deploy/compose/quickstart.yml up --build

quickstart-down: ## Stop the Docker quickstart and delete its data and keys
	docker compose -f deploy/compose/quickstart.yml down -v

frontend-install: ## Install the frontend lint and type-check tools
	cd frontend && npm ci

frontend-check: ## Type-check, lint and format-check the frontend
	cd frontend && npm run check

web-test: ## Test the consent web components
	node --test frontend/web/test

console-test: ## Test the staff console
	node --test frontend/console/test

content-check: ## Validate notice and message templates
	python3 -I backend/content/check.py

fixture: ## Regenerate the shared SDK evidence fixture in sdk/testdata
	$(BE) run ./tools/fixturegen

sdk-test: ## Check and test the Go, TypeScript, Python and Java SDKs
	cd sdk/go && $(GO) vet ./... && $(GO) test -race ./...
	$(MAKE) -C sdk/typescript install check build
	$(MAKE) -C sdk/python install check build
	cd sdk/java && sh test.sh

bench: ## Run the load benchmark (see backend/bench/README.md for flags)
	$(BE) run ./bench

docker: ## Build the container image
	docker build --build-arg VERSION=$(CURRENT_VERSION) --build-arg COMMIT=$(GIT_COMMIT) -t $(BINARY_NAME):$(CURRENT_VERSION) backend

helm-lint: ## Lint and render the Helm chart
	helm lint deploy/helm/consent --set config.file=x
	helm template ci deploy/helm/consent --set config.file=x > /dev/null
