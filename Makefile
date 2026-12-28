# Git Bash would turn a container's /path into a Windows one.
export MSYS_NO_PATHCONV := 1

SERVICE ?= wallet
DB_URL  ?= postgres://cnpg:supersecret@localhost:5432/$(SERVICE)?sslmode=disable
MIGRATE := migrate -path db/$(SERVICE)/migrations -database "$(DB_URL)"

.PHONY: migrate-up migrate-down migrate-version migrate-new migrate-force

# The same as the service's own migrations, without starting it.
migrate-up:
	go run ./cmd/$(SERVICE) -migrate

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

.PHONY: generate lint vulncheck

lint:
	gofmt -d cmd db internal
	go vet ./...
	go tool staticcheck ./...
	buf lint

# Known vulnerabilities in code we really call, ours or a dependency's.
vulncheck:
	go mod verify
	go tool govulncheck ./...

generate:
	@sqlc generate
	@buf lint
	@buf generate

PKGS ?= ./...

.PHONY: test test-integration test-race cover fuzz fuzz-seeds bench e2e loadtest loadtest-up books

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

# The fuzz seeds, like any test: no random input.
fuzz-seeds:
	go test -short -count=1 -run=Fuzz ./...

fuzz:
	go test -run=NONE -fuzz=FuzzDecodeCursor -fuzztime=20s ./internal/wallet

# On two years of history in a throwaway database.
BENCH ?= .
bench:
	go test -run=NONE -bench=$(BENCH) -benchtime=2s ./internal/wallet ./internal/gateway

# Starts every service, on containers of its own, and uses them like a client would.
e2e:
	go test -count=1 $(TESTFLAGS) ./e2e

# Needs every service running, with GATEWAY_IP_LIMIT=1000 and TRANSFER_RISK_MAX_COUNT=1000.
# PROFILE=smoke is a short one. Afterwards it checks the books.
BASE_URL ?= http://host.docker.internal:8080
PROFILE  ?= full
loadtest:
	docker run --rm -i $(DOCKER_FLAGS) -e BASE_URL=$(BASE_URL) -e PROFILE=$(PROFILE) grafana/k6:2.4.0 run - < loadtest/transfers.js
	go run ./cmd/books -since 5m

# Everything in containers, ready for: make loadtest BASE_URL=http://host.docker.internal:8090
loadtest-up: export GATEWAY_IP_LIMIT = 1000
loadtest-up: export TRANSFER_RISK_MAX_COUNT = 1000
loadtest-up: compose-up

# Checks that no transfer is stuck, and that transfers, holds and the ledger all agree.
books:
	@go run ./cmd/books

.PHONY: test-alerts

test-alerts:
	@docker compose run --rm --no-deps --entrypoint promtool prometheus check config /etc/prometheus/prometheus.yml
	@docker compose run --rm --no-deps --entrypoint promtool prometheus test rules /etc/prometheus/alerts_test.yml

APP   := auth wallet transfer notification webhook gateway
SYFT  := anchore/syft:v1.58.0@sha256:1be4f32a53fdf0e20751603b88a26853044648089a017cc5cad7f5778a9fda03
GRYPE := anchore/grype:v0.124.0@sha256:4a04a5aa499cf7b31034a7a64adc098d642ab35b76535db878503dfacf8e9a77

.PHONY: images scan compose-up compose-down

images compose-up: export VERSION = $(shell git describe --always --dirty)
images:
	docker compose --profile app build

# A list of what is in each image, then a search for known vulnerabilities in it.
# It fails on a high or critical one that has a fix. The volume keeps the scanner's database, about 5 GB.
scan: $(APP:%=scan-%)

scan-%: dist
	docker save -o dist/$*.tar cnpg/$*
	docker run --rm -v "$(CURDIR)/dist:/dist" $(SYFT) -q docker-archive:/dist/$*.tar -o syft-json=/dist/$*.syft.json -o spdx-json=/dist/$*.spdx.json
	docker run --rm -v "$(CURDIR)/dist:/dist" -v cnpg-grype-db:/.cache/grype/db $(GRYPE) -q sbom:/dist/$*.syft.json --only-fixed --fail-on high

dist:
	mkdir dist

# Everything in containers, with the gateway on port 8090. More copies: SCALE="wallet=3 transfer=2"
ifneq ($(OS),Windows_NT)
compose-up: export CNPG_UID = $(filter-out 0,$(shell id -u))
endif
compose-up: keys
	docker compose --profile app up -d --build --wait $(SCALE:%=--scale %)

# Stops our services and leaves Postgres and the rest running.
compose-down:
	docker compose --profile app rm --stop --force $(APP) $(patsubst %,%-migrate,$(filter-out gateway,$(APP)))

.PHONY: run-all run-gateway run-wallet run-auth run-transfer run-notification run-webhook run-webhook-receiver dead-letters replay-dead-letters keys certs rotate-keys run-eventlog

-include .env
export

# Send traces to Jaeger. Tests never do.
run-%: export OTEL_EXPORTER_OTLP_ENDPOINT ?= http://localhost:4318

# Every service in one terminal. Ctrl+C stops them all.
run-all:
	@"$(MAKE)" -j6 run-auth run-wallet run-transfer run-notification run-webhook run-gateway

run-auth run-wallet run-transfer run-notification run-webhook run-gateway: secrets/webhook.key secrets/tls/ops/cert.pem

run-gateway:
	go run ./cmd/gateway

run-wallet:
	go run ./cmd/wallet

run-transfer:
	go run ./cmd/transfer

run-notification:
	go run ./cmd/notification

# An older .env has no database for it, so it uses the notification service's server and login.
run-webhook: export WEBHOOK_DATABASE_URL ?= $(subst /notification,/webhook,$(NOTIFICATION_DATABASE_URL))
run-webhook:
	go run ./cmd/webhook

secrets/webhook.key:
	go run ./cmd/keygen

secrets/tls/ops/cert.pem:
	go run ./cmd/devca

# A server that checks your webhooks: make run-webhook-receiver WEBHOOK_SECRET=whsec_...
# FLAGS="-answer 503" plays a broken one, and FLAGS="-delay 30s" a dead one.
run-webhook-receiver:
	go run ./cmd/webhook-receiver $(FLAGS)

dead-letters:
	@docker compose exec -T postgres psql -U cnpg -d notification -c "SELECT stream, seq, deliveries, left(error, 70) AS error FROM dead_letters WHERE replayed_at IS NULL"

replay-dead-letters:
	go run ./cmd/notification -replay-dead-letters

run-eventlog:
	go run ./cmd/eventlog

run-auth:
	go run ./cmd/auth

.PHONY: run-job job-runs reconciliation provider-file import-settlement trial-balance

WALLET_SQL := docker compose exec -T postgres psql -U cnpg -d wallet
FILE       ?= settlement.csv
DAY        ?=

# Runs a job now, whether the service is running or not: reconcile, balances or retention,
# and with SERVICE=transfer only retention.
run-job:
	$(if $(JOB),,$(error usage: make run-job JOB=reconcile))
	@go run ./cmd/$(SERVICE) -run-job $(JOB)

# The wallet's, or with SERVICE=transfer the transfer service's.
job-runs:
	@docker compose exec -T postgres psql -U cnpg -d $(SERVICE) -c "SELECT id, job, slot, status, started_at, finished_at - started_at AS took, left(error, 50) AS error FROM (SELECT *, row_number() OVER (PARTITION BY job ORDER BY id DESC) AS n FROM job_runs) AS r WHERE n <= 10 ORDER BY job, id DESC"

# What the last reconciliation found.
reconciliation:
	@$(WALLET_SQL) -c "SELECT d->>'check' AS problem, d->>'currency' AS currency, d->>'expected' AS expected, d->>'actual' AS actual, d->>'ref' AS ref FROM job_runs, jsonb_array_elements(summary->'discrepancies') AS d WHERE id = (SELECT max(id) FROM job_runs WHERE job = 'reconcile' AND status = 'succeeded')"

# Pretends to be the payment provider: writes the file it would send for DAY, today by default.
provider-file:
	@$(WALLET_SQL) --csv -v day=$(DAY) < scripts/provider-file.sql > $(FILE)

import-settlement:
	@go run ./cmd/wallet -import-settlement $(FILE) $(if $(DAY),-day $(DAY))

# As CSV, up to the end of DAY, today by default.
trial-balance:
	@go run ./cmd/wallet -trial-balance $(if $(DAY),-day $(DAY))

.PHONY: grant-role revoke-role audit-log verify-audit

# Signing in again, or the next refresh, puts the role in the user's token.
grant-role revoke-role:
	$(if $(and $(ROLE),$(EMAIL)),,$(error usage: make $@ ROLE=reviewer EMAIL=dana@example.com))
	@go run ./cmd/auth -$@ $(ROLE) -email $(EMAIL)

# The last 20 records of one service: auth, wallet or transfer.
audit-log:
	@docker compose exec -T postgres psql -U cnpg -d $(SERVICE) -c "SELECT seq, at, actor, action, target, details, client FROM audit_log ORDER BY seq DESC LIMIT 20"

# Finds the first record someone changed. HEAD is what an earlier check printed.
verify-audit:
	@go run ./cmd/$(SERVICE) -verify-audit $(if $(HEAD),-audit-head $(HEAD))

.PHONY: profile slow-queries

INTERNAL_auth         := 9082
INTERNAL_notification := 9084
INTERNAL_webhook      := 9085
INTERNAL_gateway      := 9088
INTERNAL_wallet       := 9091
INTERNAL_transfer     := 9093

# What a service of make run-all does for 10 seconds: the functions that use the most CPU.
# KIND=heap, allocs or goroutine shows something else.
KIND ?= profile
profile: dist
	go run ./cmd/ops -o dist/$(SERVICE).$(KIND).pprof $(SERVICE) "https://localhost:$(INTERNAL_$(SERVICE))/internal/debug/pprof/$(KIND)$(if $(filter profile,$(KIND)),?seconds=10)"
	go tool pprof -top -nodecount=25 dist/$(SERVICE).$(KIND).pprof

# The queries that took the most time in every database, since Postgres started counting.
slow-queries:
	@docker compose exec -T postgres psql -q -U $(or $(POSTGRES_USER),cnpg) -d postgres -c "SET client_min_messages = warning" -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements" -c "SELECT d.datname AS database, calls, round(total_exec_time) AS total_ms, round(mean_exec_time::numeric, 2) AS mean_ms, left(regexp_replace(query, '\s+', ' ', 'g'), 90) AS query FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid ORDER BY total_exec_time DESC LIMIT 15"

# Every key and certificate. It keeps the ones that are there.
keys:
	go run ./cmd/keygen
	go run ./cmd/devca

# New certificates, also while the services run. Soon after it ends, they refuse the old ones.
certs:
	go run ./cmd/devca -renew

# New signing keys, also while the services run. FLAGS=-revoke refuses every token from the
# old ones at once.
rotate-keys:
	go run ./cmd/keygen -rotate $(FLAGS)
