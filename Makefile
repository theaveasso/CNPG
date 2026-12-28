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

TEST_DB := postgres://cnpg:supersecret@localhost:5432

.PHONY: test-db test

test-db:
	-docker compose exec -T postgres createdb -U cnpg wallet_test
	-docker compose exec -T postgres createdb -U cnpg auth_test
	-docker compose exec -T postgres createdb -U cnpg transfer_test
	-docker compose exec -T postgres createdb -U cnpg notification_test
	@migrate -path db/wallet/migrations -database "$(TEST_DB)/wallet_test?sslmode=disable" up
	@migrate -path db/auth/migrations -database "$(TEST_DB)/auth_test?sslmode=disable" up
	@migrate -path db/transfer/migrations -database "$(TEST_DB)/transfer_test?sslmode=disable" up
	@migrate -path db/notification/migrations -database "$(TEST_DB)/notification_test?sslmode=disable" up

test: export WALLET_TEST_DATABASE_URL = $(TEST_DB)/wallet_test?sslmode=disable
test: export AUTH_TEST_DATABASE_URL = $(TEST_DB)/auth_test?sslmode=disable
test: export TRANSFER_TEST_DATABASE_URL = $(TEST_DB)/transfer_test?sslmode=disable
test: export NOTIFICATION_TEST_DATABASE_URL = $(TEST_DB)/notification_test?sslmode=disable
test: export NOTIFICATION_TEST_NATS_URL = nats://localhost:4222
test: export GATEWAY_TEST_REDIS_URL = redis://localhost:6379
test:
	go test -count=1 ./...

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
