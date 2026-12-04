.PHONY: build web generate test lint a11y clean

# The version CI runs.
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0

build: web
	go build -o prospector ./cmd/prospector

web: node_modules
	npm run build

node_modules: package-lock.json
	npm ci --no-audit --no-fund
	@touch node_modules

generate:
	go generate ./api

# Needs PROSPECTOR_TEST_PG (see CLAUDE.md).
test: web
	npm run check
	npm test
	go test ./...

lint: node_modules
	npm run lint
	npm run format:check
	npm run lint:api
	$(GOLANGCI_LINT) run ./...

# Needs PROSPECTOR_TEST_PG, like the tests.
a11y: web
	npm run a11y

clean:
	rm -rf prospector web/src/lang node_modules/.vite
	find web/dist -mindepth 1 ! -name .gitkeep -delete
