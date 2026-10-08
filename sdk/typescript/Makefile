.PHONY: help install build test format lint check fix clean version

help: ## Show available commands
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

install: ## Install dependencies
	npm ci

build: ## Build the package
	npm run build

test: ## Run tests
	npm run test

format: ## Format code
	npm run format

lint: ## Run linters
	npm run lint

check: ## Run all checks (type-check + lint + format check + test)
	npm run check
	npm run test

fix: ## Auto-fix linting and formatting issues
	npm run fix

clean: ## Remove build output and node_modules
	rm -rf node_modules dist

version: ## Show current version
	@node -p "require('./package.json').version"
