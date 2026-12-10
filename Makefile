# HookRelay development commands. CI runs the same targets (see .github/workflows/ci.yml).
SHELL := /bin/bash
GO ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.11.0
TEST_DB_PORT ?= 55432
export HOOKRELAY_TEST_DATABASE_URL ?= postgres://hookrelay:hookrelay@localhost:$(TEST_DB_PORT)/hookrelay?sslmode=disable

.PHONY: help
help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-16s\033[0m %s\n",$$1,$$2}'

.PHONY: up
up: ## Start Postgres, HookRelay and the sample receiver with Docker Compose
	docker compose up -d --build
	@echo "Dashboard: http://localhost:8080  (admin@example.com / hookrelay-dev-password)"

.PHONY: demo
demo: ## Send demo webhooks through the running Compose stack
	docker compose exec hookrelay hookrelay demo

.PHONY: down
down: ## Stop the Compose stack (keeps data; use `docker compose down -v` to wipe)
	docker compose down

.PHONY: logs
logs: ## Follow HookRelay logs
	docker compose logs -f hookrelay

.PHONY: build
build: ## Build binaries into ./bin
	$(GO) build -trimpath -ldflags "-X github.com/vikramrao1994/hookrelay/internal/app.Version=$(VERSION)" -o bin/ ./cmd/...

.PHONY: run
run: build ## Run the server locally (reads .env if present)
	set -a; [ -f .env ] && . ./.env; set +a; ./bin/hookrelay serve

.PHONY: fmt
fmt: ## Format code
	gofmt -w cmd internal

.PHONY: fmt-check
fmt-check: ## Fail if code is not gofmt-formatted
	@out=$$(gofmt -l cmd internal); if [ -n "$$out" ]; then echo "Not formatted:"; echo "$$out"; exit 1; fi

.PHONY: vet
vet: ## Static analysis: go vet + staticcheck
	$(GO) vet ./...
	$(GO) run $(STATICCHECK) ./...

.PHONY: architecture
architecture: node_modules ## Comforge architecture policy (comforge.architecture.json)
	npx comforge architecture validate

node_modules: package-lock.json
	npm ci --ignore-scripts
	@touch node_modules

.PHONY: test
test: ## Unit tests (database tests are skipped without a database)
	HOOKRELAY_TEST_DATABASE_URL= $(GO) test ./...

.PHONY: test-db-up
test-db-up: ## Start a throwaway Postgres for integration tests
	@docker start hookrelay-testdb >/dev/null 2>&1 || docker run -d --name hookrelay-testdb \
	  -e POSTGRES_USER=hookrelay -e POSTGRES_PASSWORD=hookrelay -e POSTGRES_DB=hookrelay \
	  -p $(TEST_DB_PORT):5432 postgres:18-alpine >/dev/null
	@until docker exec hookrelay-testdb pg_isready -U hookrelay >/dev/null 2>&1; do sleep 0.5; done

.PHONY: test-db
test-db: test-db-up test-race ## All tests (unit, integration, end-to-end) against a throwaway Postgres

.PHONY: test-race
test-race: ## All tests with the race detector against $$HOOKRELAY_TEST_DATABASE_URL (used by CI)
	$(GO) test -race -count=1 -coverprofile=coverage.out -coverpkg=./internal/... ./...
	@$(GO) tool cover -func=coverage.out | tail -1

.PHONY: vuln
vuln: ## Dependency vulnerability scan
	$(GO) run $(GOVULNCHECK) ./...
	npm audit --omit=optional --audit-level=high

.PHONY: docker
docker: ## Build the production image
	docker build --target runtime --build-arg VERSION=$(VERSION) -t hookrelay:$(VERSION) .

.PHONY: check
check: fmt-check vet architecture test-db vuln ## Everything CI runs
