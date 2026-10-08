PKG := src/lattiq_consent

.PHONY: help install build test debug format lint check fix clean version

help: ## Show available commands
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z_-]+:.*?## / {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

install: ## Install the package and dev tools
	uv sync --all-extras

build: ## Build the sdist and wheel, then check them
	uv run python -m build
	uv run twine check dist/*

test: ## Run tests
	uv run pytest

debug: ## Debug tests with debugpy on :5678, waits for a client
	uv run --with debugpy python -m debugpy --listen 127.0.0.1:5678 --wait-for-client -m pytest

format: ## Format code
	uv run ruff format .

lint: ## Run linters (ruff, format check, mypy)
	uv run ruff check .
	uv run ruff format --check .
	uv run mypy

check: lint test ## Run all checks (lint + test)

fix: ## Auto-fix all fixable issues
	uv run ruff format .
	uv run ruff check --fix .

clean: ## Remove build artifacts and caches
	rm -rf build/ dist/ *.egg-info/ $(PKG).egg-info/
	rm -rf .pytest_cache/ .mypy_cache/ .ruff_cache/
	find . -type d -name __pycache__ -exec rm -rf {} +

version: ## Show current version
	@uv run python -c "import tomllib; print(tomllib.load(open('pyproject.toml', 'rb'))['project']['version'])"
