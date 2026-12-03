SHELL := /bin/bash
.DEFAULT_GOAL := help

COMPOSE := docker compose -f deploy/compose/docker-compose.yml
AIR     := $(shell command -v air 2>/dev/null || echo $(shell go env GOPATH)/bin/air)
GOLANGCI_LINT_VERSION := v2.14.0

-include .env
export

.PHONY: help
help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

.env: ## Create .env from the example with freshly generated local secrets
	@kr=$$(go run ./cmd/sooqunactl secret keyring) && hm=$$(go run ./cmd/sooqunactl secret hmac) && \
	mk=$$(go run ./cmd/sooqunactl secret hmac) && \
	awk -v kr="$$kr" -v hm="$$hm" -v mk="$$mk" '/^ENCRYPTION_KEYS=$$/{print "ENCRYPTION_KEYS=" kr; next} /^OAUTH_HMAC_SECRETS=$$/{print "OAUTH_HMAC_SECRETS=" hm; next} /^MEDIA_SIGNING_KEY=$$/{print "MEDIA_SIGNING_KEY=" mk; next} {print}' \
	  .env.example > .env && echo "created .env with generated local secrets"

## ---- local development ----

.PHONY: dev
dev: .env up migrate ## Start dependencies, migrate, and run api/storefront/worker with hot reload
	@test -x "$(AIR)" || go install github.com/air-verse/air@latest
	@test -d web/admin/node_modules || npm --prefix web/admin ci
	@$(MAKE) --no-print-directory -j4 dev-api dev-storefront dev-worker admin-dev

.PHONY: admin-dev admin-build admin-check
admin-dev: ## Run the admin SPA dev server (served at https://admin.sooquna.test:8443 via Caddy)
	@test -f web/admin/.env || cp web/admin/.env.example web/admin/.env
	@mkdir -p tmp/logs && npm --prefix web/admin run dev 2>&1 | tee tmp/logs/admin.log

admin-build: ## Type-check and build the admin SPA into web/admin/dist
	@npm --prefix web/admin run build

admin-check: ## Type-check the admin SPA
	@npm --prefix web/admin run typecheck

.PHONY: marketing-dev marketing-build marketing-check docs-examples api-examples api-snippets
# The public website (module 04): local hosts from .env, Arabic shown, prices
# from the dev fixture (PLANS_SOURCE=https://... to read a running API).
MARKETING_ENV_LOCAL = PUBLIC_SITE_URL=$(MARKETING_URL) PUBLIC_ADMIN_URL=$(ADMIN_URL) PUBLIC_API_URL=$(API_URL) PUBLIC_ENABLE_AR=true

marketing-dev: ## Run the website dev server (https://sooquna.test:8443 via Caddy)
	@mkdir -p tmp/logs && $(MARKETING_ENV_LOCAL) npm --prefix web/marketing run dev 2>&1 | tee tmp/logs/marketing.log

marketing-build: ## Build the website into web/marketing/dist (+ build/headers.caddy)
	@$(MARKETING_ENV_LOCAL) npm --prefix web/marketing run build

marketing-check: ## Type-check the website, its copy and claims, then build and check links
	@npm --prefix web/marketing run typecheck && $(MARKETING_ENV_LOCAL) npm --prefix web/marketing run build && npm --prefix web/marketing run check:dist

help-screenshots: ## Capture the help center's screenshots (en + ar) from a sample-data store; needs `make dev` and `make admin-dev` running (HELP_SHOTS=orders,order for some)
	cd e2e && npx playwright test -c help.config.ts

docs-examples: ## Re-record the outputs of the Liquid reference's examples (internal/theme/spec)
	go test ./internal/render -run 'TestSpecExamples|TestLiquidSpec' -update

api-examples: ## Run the Admin API docs' examples against a test store and re-record their responses (api/examples)
	go test ./internal/adminapi -run 'TestAPIDocsExamples' -update

api-snippets: ## Run the Admin API docs' code samples (cURL, Node, Python, PHP, Go, C#) against a recording server
	node web/marketing/scripts/check-api-snippets.mjs

# Output also goes to tmp/logs/<service>.log for later inspection.
dev-%:
	@mkdir -p tmp/logs && $(AIR) -c .air/$*.toml 2>&1 | tee tmp/logs/$*.log

.PHONY: up
up: ## Start local dependencies (postgres, valkey, meili, s3, mailpit, gotenberg, caddy)
	$(COMPOSE) up -d --wait postgres valkey
	$(COMPOSE) up -d

.PHONY: down
down: ## Stop local dependencies (data kept)
	$(COMPOSE) down

.PHONY: reset
reset: ## Stop dependencies and DELETE all local data volumes
	$(COMPOSE) --profile observability down -v

.PHONY: obs-up
obs-up: ## Start Grafana LGTM (traces/logs/metrics) at http://localhost:3300
	$(COMPOSE) --profile observability up -d lgtm

.PHONY: psql
psql: ## psql into the local database as sooquna_owner
	$(COMPOSE) exec postgres psql -U sooquna_owner -d sooquna

## ---- database ----

.PHONY: migrate
migrate: .env ## Apply migrations
	go run ./cmd/migrate up

.PHONY: seed
seed: .env ## Seed dev stores with sample data (ARGS="--stores 4 --industry mixed"; refuses production)
	go run ./cmd/seed $(ARGS)

.PHONY: migrate-status
migrate-status: .env ## Show migration status
	go run ./cmd/migrate status

.PHONY: lint-rls
lint-rls: .env ## Check every tenant table has ENABLE+FORCE RLS and tenant_isolation
	go run ./cmd/migrate lint-rls

.PHONY: migrate-down
migrate-down: .env ## Roll back the latest migration (local only)
	go run ./cmd/migrate down

.PHONY: sqlc graphql
graphql: ## Regenerate the GraphQL APIs' code from api/graphql (specs-v2/56)
	cd internal/gql/admin && go run github.com/99designs/gqlgen generate --config gqlgen.yml
	cd internal/gql/storefront && go run github.com/99designs/gqlgen generate --config gqlgen.yml

sqlc: ## Regenerate type-safe query code from db/queries (sqlc in Docker)
	docker run --rm -u $$(id -u):$$(id -g) -v $(CURDIR):/src -w /src sqlc/sqlc:1.31.1 generate

.PHONY: migration
migration: ## Create a migration: make migration name=add_products
	@test -n "$(name)" || (echo "usage: make migration name=<desc>" && exit 1)
	@f=db/migrations/$$(date -u +%Y%m%d%H%M)_$(name).sql; \
	printf -- '-- +goose Up\n\n-- +goose Down\n' > $$f; echo "created $$f"

## ---- quality ----

.PHONY: test
test: ## Run all tests (integration tests need Docker)
	go test -race ./...

.PHONY: test-unit
test-unit: ## Run unit tests only
	go test -race -short ./...

.PHONY: lint
lint: ## Run golangci-lint
	GOTOOLCHAIN=go$$(go list -m -f '{{.GoVersion}}') go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

.PHONY: vuln
vuln: ## Run govulncheck
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

## ---- build ----

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X github.com/sooquna/sooquna/internal/platform/buildinfo.Version=$(VERSION) \
           -X github.com/sooquna/sooquna/internal/platform/buildinfo.Commit=$(COMMIT)
BINS    := api storefront worker migrate sooqunactl

STATIC_BINS := api migrate sooqunactl ops-api ops-decoy opsctl
VIPS_BINS   := storefront worker seed

.PHONY: build
build: ## Build all binaries into ./bin (storefront/worker need libvips-dev)
	@for b in $(STATIC_BINS); do CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$$b ./cmd/$$b || exit 1; done
	@for b in $(VIPS_BINS); do CGO_ENABLED=1 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$$b ./cmd/$$b || exit 1; done

CLI_TARGETS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

.PHONY: cli
cli: ## Build the sooquna CLI for every platform into dist/cli (archives, SHA256SUMS, install.sh; specs-v2/47)
	@for t in $(CLI_TARGETS); do os=$${t%/*}; arch=$${t#*/}; n=sooquna_$${os}_$${arch}; ext=; [ $$os = windows ] && ext=.exe; \
	  mkdir -p dist/cli/build/$$n && CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/cli/build/$$n/sooquna$$ext ./cmd/sooquna || exit 1; \
	  if [ $$os = windows ]; then (cd dist/cli/build/$$n && zip -qo ../../$$n.zip sooquna.exe); else tar -czf dist/cli/$$n.tar.gz -C dist/cli/build/$$n sooquna; fi; done
	@cp deploy/cli/install.sh dist/cli/ && echo $(VERSION) > dist/cli/VERSION
	@cd dist/cli && sha256sum sooquna_*.tar.gz sooquna_*.zip > SHA256SUMS && cat SHA256SUMS

.PHONY: images
images: ## Build distroless images for all binaries
	@for b in api migrate; do docker build -f deploy/docker/Dockerfile --target static --build-arg BIN=$$b \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t sooquna-$$b:$(VERSION) . || exit 1; done
	@for b in $(VIPS_BINS); do docker build -f deploy/docker/Dockerfile --target vips --build-arg BIN=$$b --build-arg CGO=1 \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t sooquna-$$b:$(VERSION) . || exit 1; done
