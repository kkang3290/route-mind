GO ?= go
BASE_REF ?= HEAD
NAME ?=
STEPS ?= 1
GOVULNCHECK_VERSION := v1.1.4
GO_PACKAGES := ./cmd/... ./internal/... ./pkg/... ./migrations/...
.PHONY: test race integration coordination-integration integration-all coordination-smoke vet build build-go check mock run bootstrap migration-new migration-checksum migration-verify migrate-status migrate-up migrate-down vuln frontend-install frontend-check frontend-build contracts contracts-check browser smoke

test:
	$(GO) test $(GO_PACKAGES)
race:
	$(GO) test -race $(GO_PACKAGES)
integration:
	@test -n "$$TEST_DATABASE_URL" || { printf '%s\n' 'TEST_DATABASE_URL must select a disposable *_test database'; exit 1; }
	$(GO) test -race -tags=integration $(GO_PACKAGES)
coordination-integration:
	@test -n "$$TEST_REDIS_URL" || { printf '%s\n' 'TEST_REDIS_URL must select a disposable Redis service'; exit 1; }
	$(GO) test -race -tags=redis_integration $(GO_PACKAGES)
integration-all:
	@test -n "$$TEST_DATABASE_URL" && test -n "$$TEST_REDIS_URL" || { printf '%s\n' 'TEST_DATABASE_URL and TEST_REDIS_URL are required'; exit 1; }
	$(GO) test -race -tags=integration,redis_integration $(GO_PACKAGES)
smoke: build
	$(GO) test -tags=integration,smoke ./internal/app -run '^TestBinarySmoke$$' -count=1 -v
coordination-smoke: build
	$(GO) test -tags=integration,smoke ./internal/app -run '^TestCoordinationBinarySmoke$$' -count=1 -v
vet:
	$(GO) vet $(GO_PACKAGES)
frontend-install:
	npm --prefix web ci --ignore-scripts
frontend-check:
	npm --prefix web run typecheck
	npm --prefix web run lint
	npm --prefix web test
frontend-build:
	npm --prefix web run build
build: frontend-build
	mkdir -p bin
	$(GO) build -tags=console -trimpath -o bin/route-mind ./cmd/route-mind
	$(GO) build -trimpath -o bin/migrate ./cmd/migrate
	$(GO) build -trimpath -o bin/mock-provider ./cmd/mock-provider
# Public Go packages and migration/development binaries work without Node/assets.
build-go:
	mkdir -p bin
	$(GO) build -trimpath -o bin/route-mind ./cmd/route-mind
	$(GO) build -trimpath -o bin/migrate ./cmd/migrate
	$(GO) build -trimpath -o bin/mock-provider ./cmd/mock-provider
check: test race vet migration-verify frontend-check contracts-check build
contracts:
	$(GO) run ./cmd/admin-contract > api/admin.openapi.yaml
	npm --prefix web run contracts
contracts-check:
	$(GO) run ./cmd/admin-contract | cmp - api/admin.openapi.yaml
	npm --prefix web run contracts -- --check
browser: frontend-build
	@test -n "$$TEST_DATABASE_URL" || { printf '%s\n' 'TEST_DATABASE_URL must select a disposable *_test database'; exit 1; }
	$(GO) test -tags=integration,browser,console ./internal/app -run TestConsoleBrowser -count=1 -v
mock:
	$(GO) run ./cmd/mock-provider
run: frontend-build
	$(GO) run -tags=console ./cmd/route-mind serve -conf configs/config.yaml
bootstrap:
	$(GO) run ./cmd/route-mind bootstrap -conf configs/config.yaml
migration-new:
	$(GO) run ./cmd/migrate new --dir=migrations --name=$(NAME)
migration-checksum:
	$(GO) run ./cmd/migrate checksum --dir=migrations
migration-verify:
	$(GO) run ./cmd/migrate verify --dir=migrations --base-ref=$(BASE_REF)
migrate-status:
	$(GO) run ./cmd/migrate status
migrate-up:
	$(GO) run ./cmd/migrate up
migrate-down:
	$(GO) run ./cmd/migrate down --steps=$(STEPS) --ack-data-loss
vuln:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) $(GO_PACKAGES)

.PHONY: capacity
capacity:
	$(GO) test -count=1 -timeout 0 -v -tags=integration,redis_integration,capacity -run '^TestMixedCapacity$$' ./internal/app
