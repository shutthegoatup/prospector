SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
MAKEFLAGS += --warn-undefined-variables --no-builtin-rules
.DELETE_ON_ERROR:
.DEFAULT_GOAL := build

# The versions CI runs.
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
DEADCODE ?= go run golang.org/x/tools/cmd/deadcode@v0.53.0
GOVULNCHECK ?= go run golang.org/x/vuln/cmd/govulncheck@v1.10.0
ACTIONLINT ?= go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

.PHONY: help
help: ## List the targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-zA-Z0-9_-]+:.*## / { printf "  %-10s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

.PHONY: build
build: web ## Build the web app and the binary that embeds it
	go build -o prospector ./cmd/prospector

.PHONY: web
web: node_modules ## Build the web app into web/dist
	npm run build

node_modules: package-lock.json
	npm ci --no-audit --no-fund
	@touch node_modules

.PHONY: generate
generate: ## Regenerate the API's Go code from the specs
	go generate ./api

.PHONY: test
test: web ## Type-check and run the Vitest and Go tests (needs PROSPECTOR_TEST_PG)
	npm run check
	npm test
	go test ./...

.PHONY: lint
lint: node_modules ## Run every linter CI runs
	npm run lint
	npm run format:check
	npm run lint:api
	$(GOLANGCI_LINT) run ./...
	@# Its own exit status first: a deadcode that failed to load prints nothing either.
	out=$$($(DEADCODE) -test ./...); \
	dead=$$(printf '%s\n' "$$out" | grep -v -e '^node_modules/' -e '^$$' || true); \
	if [ -n "$$dead" ]; then echo "$$dead"; exit 1; fi
	@# Without shellcheck, actionlint passes the workflows' scripts unread.
	@command -v shellcheck >/dev/null || { echo "make lint needs shellcheck on PATH"; exit 1; }
	$(ACTIONLINT)

.PHONY: fmt
fmt: node_modules ## Format, and fix what the linters can
	npm run format
	$(GOLANGCI_LINT) run --fix ./...

.PHONY: a11y
a11y: web ## Check every page with axe in Chromium (needs PROSPECTOR_TEST_PG)
	npm run a11y

.PHONY: vulncheck
vulncheck: ## Report known vulnerabilities in the code this module calls
	$(GOVULNCHECK) ./...

.PHONY: check
check: lint test a11y ## Everything a change must pass before it is done

.PHONY: clean
clean: ## Remove what the builds wrote
	rm -rf prospector web/src/lang node_modules/.vite
	find web/dist -mindepth 1 ! -name .gitkeep -delete
