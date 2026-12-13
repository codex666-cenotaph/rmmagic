SHELL := /bin/bash
DATABASE_URL ?= postgres://rmm:rmm-dev-only@localhost:5432/rmm?sslmode=disable
# Password the dev server's restricted rmm_app login gets (provision-app-role).
APP_DB_PASSWORD ?= rmm-app-dev-only

.PHONY: branch build build-web test test-integration lint vet proto migrate-up migrate-down dev-stack dev-stack-down dev e2e clean agent-binaries agent-packages collector-packages

# Start a branch named after the version it ships in (docs/RELEASING.md):
#   make branch TYPE=feature NAME=customer-reports   → feature/0.1.1/customer-reports
branch:
	@[ -n "$(TYPE)" ] && [ -n "$(NAME)" ] || { echo "usage: make branch TYPE=feature|fix|chore|docs|hotfix NAME=<topic> [FROM=release/X.Y]"; exit 2; }
	scripts/new-branch.sh "$(TYPE)" "$(NAME)" $(FROM)

build:
	cd server && go build ./...
	cd agent && CGO_ENABLED=0 go build ./...
	cd shared && go build ./...
	cd collector && CGO_ENABLED=0 go build ./...
	cd mcp && go build ./...

build-web:
	cd web && npm ci && npm run build

test:
	cd server && go test ./...
	cd agent && go test ./...
	cd shared && go test ./...
	cd collector && go test ./...
	cd mcp && go test ./...

# Integration tests (RLS tenant-isolation probes, full API flows) need a
# real Postgres; they reset the schema of the target database.
test-integration: dev-stack
	cd server && RMM_TEST_DATABASE_URL="$(DATABASE_URL)" go test ./internal/api/ -run TestAPIIntegration -v

vet:
	cd server && go vet ./...
	cd agent && go vet ./...
	cd shared && go vet ./...
	cd collector && go vet ./...
	cd mcp && go vet ./...

lint: vet
	@command -v staticcheck >/dev/null && \
		(cd server && staticcheck ./... && cd ../agent && staticcheck ./...) || \
		echo "staticcheck not installed; skipping (go install honnef.co/go/tools/cmd/staticcheck@latest)"

proto:
	cd proto && buf lint && buf generate

migrate-up:
	migrate -path server/migrations -database "$(DATABASE_URL)" up

migrate-down:
	migrate -path server/migrations -database "$(DATABASE_URL)" down 1

dev-stack:
	deploy/lib/postgres-upgrade.sh docker-compose.yml
	docker compose up -d --wait

dev-stack-down:
	docker compose down

# dev starts the backend (port 8080) and the Vite HMR dev server (port
# 5173) together. Open http://localhost:5173 in your browser; API
# requests are proxied to the backend automatically by vite.config.ts.
# Requires dev-stack to be running first (make dev-stack) and the
# migrations applied (make migrate-up). Like the container entrypoint, it
# first lets rmm_app log in, then runs the server as rmm_app.
dev: dev-stack
	@trap 'kill 0' EXIT; \
	export RMM_DATABASE_URL="$(DATABASE_URL)" RMM_APP_ROLE=rmm_app RMM_APP_DB_PASSWORD="$(APP_DB_PASSWORD)"; \
	go run ./server/cmd/rmmserver provision-app-role || exit 1; \
	RMM_MASTER_KEY=$$(grep RMM_MASTER_KEY .env 2>/dev/null | cut -d= -f2 || echo "0000000000000000000000000000000000000000000000000000000000000000") \
	RMM_COOKIE_SECURE=false \
	RMM_STORAGE_DIR="$(CURDIR)/.dev-releases" \
	go run ./server/cmd/rmmserver & \
	cd web && npm run dev & \
	wait

e2e: dev-stack
	@echo "e2e harness lands in M2 (agent enrollment round-trip)"

# Cross-compile static agent binaries (linux amd64/arm64, windows amd64).
agent-binaries:
	agent/packaging/build.sh --bin-only

# Build the agent binaries and package them as .deb and .rpm (needs nfpm:
# go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest). Artifacts land
# in agent/packaging/dist/.
agent-packages:
	agent/packaging/build.sh

# Build the hardware collector (rmmcollector) .deb/.rpm packages into
# collector/packaging/dist/ (needs nfpm, as above).
collector-packages:
	collector/packaging/build.sh

clean:
	rm -rf bin/ agent/packaging/dist/ collector/packaging/dist/
