SERVICE ?= wallet
DB_URL  ?= postgres://cnpg:supersecret@localhost:5432/$(SERVICE)?sslmode=disable
MIGRATE := migrate -path db/$(SERVICE)/migrations -database "$(DB_URL)"

.PHONY: migrate-up migrate-down migrate-version migrate-new migrate-force

migrate-up:
	@$(MIGRATE) up

migrate-down:
	@$(MIGRATE) down 1

migrate-version:
	@$(MIGRATE) version

# Use only after checking the real schema: marks the DB as being at $(version), runs nothing.
migrate-force:
	$(if $(version),,$(error usage: make migrate-force version=N))
	@$(MIGRATE) force $(version)

migrate-new:
	$(if $(name),,$(error usage: make migrate-new name=add_something))
	migrate create -ext sql -dir db/$(SERVICE)/migrations -seq $(name)

.PHONY: generate

generate:
	@sqlc generate
	@buf lint
	@buf generate

PKGS ?= ./...

.PHONY: test test-integration test-race cover fuzz loadtest

# Fast tests, without Docker.
test:
	go test -short -count=1 $(TESTFLAGS) $(PKGS)

# Every test, on throwaway containers.
test-integration:
	go test -count=1 -p 4 $(TESTFLAGS) $(PKGS)

test-race:
	go test -race -count=1 -p 4 $(TESTFLAGS) $(PKGS)

cover:
	go test -count=1 -p 4 -coverprofile=cover.out $(TESTFLAGS) $(PKGS)
	go tool cover -func=cover.out

fuzz:
	go test -run=NONE -fuzz=FuzzDecodeCursor -fuzztime=20s ./internal/wallet

# Needs every service running, with GATEWAY_IP_LIMIT=1000.
BASE_URL ?= http://host.docker.internal:8080
loadtest:
	docker run --rm -i -e BASE_URL=$(BASE_URL) grafana/k6:2.4.0 run - < loadtest/transfers.js

.PHONY: test-alerts

test-alerts:
	@docker compose run --rm --no-deps --entrypoint promtool prometheus test rules /etc/prometheus/alerts_test.yml

.PHONY: run-all run-gateway run-wallet run-auth run-transfer run-notification dead-letters replay-dead-letters keys run-eventlog

-include .env
export

# Send traces to Jaeger. Tests never do.
run-%: export OTEL_EXPORTER_OTLP_ENDPOINT ?= http://localhost:4318

# Every service in one terminal. Ctrl+C stops them all.
run-all:
	@$(MAKE) -j5 run-auth run-wallet run-transfer run-notification run-gateway

run-gateway:
	go run ./cmd/gateway

run-wallet:
	go run ./cmd/wallet

run-transfer:
	go run ./cmd/transfer

run-notification:
	go run ./cmd/notification

dead-letters:
	@docker compose exec -T postgres psql -U cnpg -d notification -c "SELECT stream, seq, deliveries, left(error, 70) AS error FROM dead_letters WHERE replayed_at IS NULL"

replay-dead-letters:
	go run ./cmd/notification -replay-dead-letters

run-eventlog:
	go run ./cmd/eventlog

run-auth:
	go run ./cmd/auth

keys:
	go run ./cmd/keygen
