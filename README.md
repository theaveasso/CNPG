# CNPG

A payments backend in Go: wallets, deposits and transfers on a double-entry ledger, split into services that stay correct when requests repeat, collide or fail halfway.

**What it guarantees**

| When this happens | The result |
|---|---|
| The same deposit arrives 10 times at once | the money arrives once, and the rest get the saved response |
| 20 transfers of $10 race for a $50 wallet | exactly 5 succeed, and the balance never goes below zero |
| The message broker is down | money still moves, and events go out when it's back |
| A service crashes halfway through a transfer | a worker finishes it, or gives the money back |
| The mail server is down | emails are tried 5 times, then kept so you can send them again |
| Redis is down | requests still work, more slowly and without rate limits |
| A service gets `SIGTERM` | it says it isn't ready, finishes the requests in progress, then closes its connections |
| Several copies of a service start on a new database | one applies the migrations and the others wait for it |

The reasoning behind each part: [What a Go server needs before you trust it with money](https://theaveasso.github.io/theaveasso/blog/production-ready-go-server/).

## Architecture

```mermaid
flowchart TD
    client["Client"] -- "HTTP + JSON" --> gw["Gateway :8080"]
    gw -- "HTTP" --> auth["Auth :8082"]
    gw -- "gRPC" --> wallet["Wallet :9081"]
    gw -- "gRPC" --> transfer["Transfer :9083"]
    transfer -- "hold, capture, release" --> wallet
    transfer --> tdb[("Postgres: transfer")]
    gw -- "rate limits" --> redis[("Redis")]
    auth --> adb[("Postgres: auth")]
    wallet -- "ledger, idempotency keys, outbox" --> wdb[("Postgres: wallet")]
    wallet -- "response cache" --> redis
    wdb -- "outbox relay" --> nats["NATS JetStream"]
    tdb -- "outbox relay" --> nats
    nats --> log["eventlog"]
    nats --> note["Notification :8084"]
    note -- "email addresses" --> auth
    note --> ndb[("Postgres: notification")]
    note -- "SMTP" --> mail["Mailpit"]
```

| Service | Job |
|---|---|
| **gateway** | The public API: checks tokens, limits requests, handles CORS, forwards to the services |
| **auth** | Accounts, passwords, access tokens and refresh tokens |
| **wallet** | The ledger, holds, idempotency and events |
| **transfer** | Moves money between wallets as a saga: hold, then capture or release |
| **notification** | Emails users when a transfer is sent, received or fails |
| **eventlog** | A small durable consumer that prints wallet and transfer events |

## What's inside

**Correct money**
- Double-entry ledger. Postgres itself rejects a transaction that doesn't balance, or any change to past entries.
- Holds take a row lock on the wallet, so transfers can't overdraw it. A hold can expire, and then the money goes back. Transactions retry on serialization failures.
- Idempotency keys, saved in the same transaction as the money.

**Reliable services**
- Transactional outbox with a relay to NATS JetStream: no lost events, and no events about money that never moved.
- gRPC with deadlines, a retry budget, and retries only on calls that are safe to repeat.
- Ordered graceful shutdown, and time limits on servers and calls.
- Liveness on `/healthz`, and readiness on `/readyz`, which names the dependency that is down.

**A safe edge**
- Token-bucket rate limits in Redis, shared by every gateway: per IP on login, per user after it.
- Ed25519 access tokens that each service verifies by itself.
- Refresh tokens that work once. Reusing an old one revokes the session.
- Argon2id passwords, with a limit on how many are hashed at a time.

**Easy to operate**
- Structured logs, with one request ID and trace ID followed across HTTP and gRPC.
- One error format for the whole API. Internal details go to the logs, not to clients.
- Settings checked at startup, with every problem reported at once.
- One OpenTelemetry trace per request, across HTTP, gRPC, the outbox and NATS, up to the email it causes.
- Prometheus metrics and a Grafana dashboard: traffic, errors, latency, transfers and outbox lag.

- Migrations are built into each service, which can apply them as a separate step with `-migrate`.
- Images with no shell that run as a non-root user on a read-only filesystem. CI scans them for known vulnerabilities and lists what's inside.

**Built with** Go, PostgreSQL (pgx, sqlc), Redis, NATS JetStream, gRPC (buf), OpenTelemetry, Prometheus, Grafana and Docker Compose.

## Run it

You need Go 1.27+, Docker and Make.

```bash
cp .env.example .env
docker compose up -d --wait
make keys
```

Then start every service. Each one applies its own migrations first. Ctrl+C stops them all:

```bash
make run-all
```

To watch the events too, run `make run-eventlog` in a second terminal. `make run-wallet` and the others start one service each.

### Everything in containers

```bash
make compose-up
```

This builds the images and starts all five services beside Postgres and the rest, with the gateway on http://localhost:8090. Only the gateway has a port on your computer, so `make run-all` can run at the same time, on the same databases. `make compose-down` stops the services and leaves the rest running. A plain `docker compose up -d` never starts them.

For more copies of a service: `docker compose --profile app up -d --scale wallet=3`.

## Health and migrations

The gateway answers on its metrics port, 9080, and never on the public one. Transfer answers on 8083, and the others on their HTTP port.

| Path | Fails when | Use it to |
|---|---|---|
| `/healthz` | the process doesn't answer | restart it |
| `/readyz` | a dependency it can't work without is down, or it is shutting down | stop sending it traffic |

```json
{"status":"ready","checks":{"nats":"up","postgres":"up","redis":"down"}}
```

This wallet still works without Redis, so it stays ready. The reason something is down is in the logs only. A probe can take 2 seconds to answer, so give it a timeout of 3 or more.

Each service also has two flags: `-healthcheck` exits 0 if the running service is ready, and `-migrate` applies the migrations and exits. The gateway has no database, so it has no `-migrate`. The others need only their database URL for it.

| Setting | Default | What it does |
|---|---|---|
| `MIGRATE_ON_START` | `true` in dev, `false` in prod | apply migrations at startup. When it's off, a service refuses to start on a database that is behind |
| `AUTH_DRAIN_DELAY`, `WALLET_DRAIN_DELAY`, `TRANSFER_DRAIN_DELAY`, `NOTIFICATION_DRAIN_DELAY`, `GATEWAY_DRAIN_DELAY` | `0s` | how long `/readyz` fails before the servers stop, so load balancers can notice |
| `APP_GATEWAY_PORT` | `8090` | the gateway's port with `make compose-up` |
| `CNPG_UID` | `65532` | the user the containers run as. On Linux, `make compose-up` sets it to you, so they can read your keys |

## Try it

These commands use [jq](https://jqlang.org).

```bash
API=http://localhost:8080
JSON='Content-Type: application/json'
LOGIN='{"email":"alice@example.com","password":"correct horse battery"}'

curl -s $API/v1/auth/register -H "$JSON" -d "$LOGIN"
TOKEN=$(curl -s $API/v1/auth/login -H "$JSON" -d "$LOGIN" | jq -r .access_token)
WALLET=$(curl -s $API/v1/wallets -H "Authorization: Bearer $TOKEN" -H "$JSON" \
  -d '{"currency":"USD"}' | jq -r .id)
```

Send the same $50 deposit ten times at once, then look at the balance. Amounts are in cents:

```bash
for i in $(seq 10); do
  curl -s $API/v1/wallets/$WALLET/deposits \
    -H "Authorization: Bearer $TOKEN" -H "$JSON" -H "Idempotency-Key: deposit-1" \
    -d '{"amount":5000,"currency":"USD"}' &
done; wait

curl -s $API/v1/wallets/$WALLET/balance -H "Authorization: Bearer $TOKEN"
```

```json
{"wallet_id":"b7cc4296-d9c5-4b8c-8796-615cfa40b295","balance":{"amount":5000,"currency":"USD"}}
```

The `eventlog` terminal shows one deposit, not ten:

```
#11 07:03:36 wallet.deposit.completed.v1 about b7cc4296-d9c5-4b8c-8796-615cfa40b295 (delivery 1)
```

The emails are in your browser at http://localhost:8025. Mailpit catches them all, so nothing reaches real people. If the mail server was down too long, `make dead-letters` lists what wasn't sent, and `make replay-dead-letters` sends it.

## See what it's doing

| Open | To see |
|---|---|
| http://localhost:16686 | Jaeger: search for the `gateway` service, then open a `POST /v1/transfers` trace |
| http://localhost:3000/d/cnpg | Grafana: the dashboard |
| http://localhost:9090 | Prometheus: the raw metrics |
| http://localhost:9090/alerts | The alerts: a service is down, too many errors, stuck events, unsent emails |

`sh scripts/traffic.sh` sends steady requests, so the charts have something to show. It uses port 8080; for the containers, run it with `API=http://localhost:8090`. Jaeger stays empty until the Go services run. Every log line in a request has a `trace_id` you can paste into Jaeger.

## API

| Method and path | What it does | Needs |
|---|---|---|
| `POST /v1/auth/register` | create an account | |
| `POST /v1/auth/login` | get an access token and a refresh token | |
| `POST /v1/auth/refresh` | swap a refresh token for new tokens | |
| `POST /v1/auth/logout` | end the session | |
| `GET /v1/auth/me` | the current user | token |
| `POST /v1/wallets` | open a wallet, in USD or KHR | token |
| `GET /v1/wallets/{id}` | one wallet | token |
| `GET /v1/wallets/{id}/balance` | its balance | token |
| `GET /v1/wallets/{id}/entries` | its history, in pages (`limit`, `cursor`) | token |
| `POST /v1/wallets/{id}/deposits` | add money | token, `Idempotency-Key` |
| `POST /v1/transfers` | move money to another wallet | token, `Idempotency-Key` |

## Project layout

```
cmd/                 one small main per program
internal/
  auth/              accounts, passwords, tokens
  gateway/           routes, proxy, rate limits, CORS
  notification/      transfer emails, retries and dead letters
  transfer/          the transfer saga, its worker and gRPC server
  wallet/            ledger, holds, REST and gRPC servers
    walletclient/    gRPC client with deadlines and retries
    walletevents/    the events other services can read
  platform/          shared pieces: errors, logging, health checks, migrations, idempotency, outbox, test containers, ...
db/                  migrations, built into the services, and SQL queries
proto/               gRPC contracts
gen/                 code generated by buf
deploy/              Postgres, Prometheus and Grafana settings
loadtest/            k6 load test
Dockerfile           one for all five services
.github/workflows/   CI
```

`make generate` rebuilds the sqlc and gRPC code. `make migrate-new SERVICE=wallet name=add_something` starts a migration; it and `make migrate-down` need [golang-migrate](https://github.com/golang-migrate/migrate). Tests:

| Command | What it runs |
|---|---|
| `make test` | the fast tests, without Docker |
| `make test-integration` | every test, on throwaway Postgres, NATS and Redis containers |
| `make test-race` | the same, under the race detector |
| `make cover` | the same, with test coverage |
| `make lint` | gofmt, vet, staticcheck and buf lint |
| `make test-alerts` | the Prometheus config and alert rules |
| `make images scan` | builds the images, writes an SBOM for each to `dist/`, and fails on a serious vulnerability that has a fix. The first run downloads a database of about 5 GB, kept in the `cnpg-grype-db` volume |
| `make fuzz` | random page cursors, for 20 seconds |
| `make loadtest` | 90 seconds of transfers through the running services; start them with `GATEWAY_IP_LIMIT=1000` |

## Not done yet

- End-to-end tests that run all the services together. Today each package is tested on its own, against real databases in containers.
- Deposits from a real payment provider. For now, any user can fund their own wallet.
- TLS between services.
- Trusted proxy addresses, so the IP limit works behind a load balancer.
