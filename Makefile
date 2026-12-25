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

.PHONY: run-gateway run-wallet run-auth keys run-eventlog

-include .env
export

run-gateway:
	go run ./cmd/gateway

run-wallet:
	go run ./cmd/wallet

run-eventlog:
	go run ./cmd/eventlog

run-auth:
	go run ./cmd/auth

keys:
	go run ./cmd/keygen
