GO        ?= go
BIN       := bin
COMPOSE   := docker compose -f deploy/docker-compose.yml
SEEDS     ?= 1 2 3 4 5 6 7
DSN       ?= postgres://postgres:postgres@127.0.0.1:5432/jobsched?sslmode=disable

.PHONY: generate lint test build chaos-smoke chaos-sweep bench up down migrate

generate:
	buf lint
	buf generate

build:
	$(GO) build -o $(BIN)/ ./cmd/...

lint:
	golangci-lint run ./...
	$(GO) vet ./...
	$(GO) vet -tags bench ./...

test:
	$(GO) test -race -count=1 ./...

chaos-smoke: build
	JOBSCHED_ALLOW_CHAOS=1 $(GO) run ./cmd/chaos smoke --bin $(BIN) --seeds "$(SEEDS)"

chaos-sweep: build
	JOBSCHED_ALLOW_CHAOS=1 $(GO) run ./cmd/chaos sweep --bin $(BIN) --runs 50 --duration 60s --out chaos-out

bench:
	$(GO) run -tags bench ./cmd/bench --out docs/bench-results

up:
	$(COMPOSE) up -d --build

down:
	$(COMPOSE) down -v

migrate:
	$(GO) run ./cmd/schedulerd migrate --database-url "$(DSN)"
