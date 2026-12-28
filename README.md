# CNPG

A payments backend in Go: wallets, deposits and transfers on a double-entry ledger, split into services that stay correct when requests repeat, collide or fail halfway.

**What it guarantees**

| When this happens | The result |
|---|---|
| The same deposit arrives 10 times at once | the money arrives once, and the rest get the saved response |
| The same currency quote is used 10 times at once | it converts once, and the rest are told it was used |
| Every exchange rate is out of date | conversions are refused, and the rest works |
| 20 transfers of $10 race for a $50 wallet | exactly 5 succeed, and the balance never goes below zero |
| The message broker is down | money still moves, and events go out when it's back |
| A service crashes halfway through a transfer | a worker finishes it, or gives the money back. An alert fires if one waits for more than two minutes |
| The wallet is down for minutes | callers reach it again within seconds of its return, and the transfers that waited are finished |
| The mail server is down | emails are tried 5 times, then kept so you can send them again |
| A user's webhook server is down | deliveries are retried for a day, then kept until the user turns the endpoint on again. The other endpoints don't wait for it |
| Redis is down | requests still work, more slowly and without rate limits. Risk limits still hold: Postgres does the counting |
| 20 refunds race for one transfer | they never add up to more than the transfer |
| A transfer looks risky | the money is set aside until a person decides, and goes back if nobody does |
| Three copies of the wallet run at once | one leader runs the nightly jobs, and another takes over if it dies |
| Slow statements and reports pile up | they wait for each other, on connections of their own. Payments don't wait for them |
| Everything was down when a job was due | it runs once when a copy is back |
| The payment provider's file is imported twice | nothing changes the second time |
| Someone guesses passwords | after 5 failures on an account it has to wait, longer each time, and nothing shows which accounts exist |
| A stolen refresh token is used | the second use ends the session, for the thief too |
| A certificate or signing key is replaced | the services pick it up while they run, and nobody is signed out |
| Someone edits the audit log, as the database's owner | `make verify-audit` finds the first record that was changed |
| A service gets `SIGTERM` | it says it isn't ready, finishes the requests in progress, then closes its connections |
| Several copies of a service start on a new database | one applies the migrations and the others wait for it |

The reasoning behind each part: [What a Go server needs before you trust it with money](https://theaveasso.github.io/theaveasso/blog/production-ready-go-server/).

## Architecture

```mermaid
flowchart TD
    client["Client"] -- "HTTP + JSON" --> gw["Gateway :8080"]
    gw -- "HTTPS" --> auth["Auth :9082"]
    gw -- "gRPC" --> wallet["Wallet :9081"]
    gw -- "gRPC" --> transfer["Transfer :9083"]
    staff["Reviewer"] -- "HTTPS" --> review["Transfer reviews :9093"]
    review --- transfer
    transfer -- "hold, capture, release" --> wallet
    transfer -- "what each user sent lately" --> redis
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
    gw -- "HTTPS" --> hook["Webhook :9085"]
    nats --> hook
    hook --> hdb[("Postgres: webhook")]
    hook -- "signed HTTPS" --> theirs["Users' servers"]
    note -- "SMTP" --> mail["Mailpit"]
```

Our services only talk to each other over mutual TLS: see [Security](#security).

| Service | Job |
|---|---|
| **gateway** | The public API: checks tokens, limits requests, handles CORS, forwards to the services |
| **auth** | Accounts, passwords, access tokens and refresh tokens |
| **wallet** | The ledger, holds, currency conversion, statements, nightly checks, idempotency and events |
| **transfer** | Moves money between wallets as a saga: check the risk, hold, then capture or release. Reviews and refunds too |
| **notification** | Emails users when a transfer is sent, received, checked, refunded or fails |
| **webhook** | Sends the same news to users' own servers: signed, retried and logged |
| **eventlog** | A small durable consumer that prints wallet and transfer events |

## What's inside

**Correct money**
- Double-entry ledger. Postgres itself rejects a transaction that doesn't balance, or any change to past entries.
- Holds take a row lock on the wallet, so transfers can't overdraw it. A hold can expire, and then the money goes back. Transactions retry on serialization failures.
- Idempotency keys, saved in the same transaction as the money.
- Currency conversion with quotes that expire and work once. Rates are exact decimals, rounding never favours the customer, and every currency balances on its own.
- Refunds, in full or in parts, by the receiver. A refund is a transfer of its own, linked to the original.
- Balances that stay fast however long the history is: a stored balance, plus the entries after it. Storing one takes no lock that a payment waits for, and the nightly check compares every one with the full sum.
- A nightly check of the whole ledger, and of our deposits against the payment provider's file.
- CSV statements whose lines add up from the opening to the closing balance.

**Careful with risk**
- Rules on how often and how much a user sends, large amounts, new wallets and new recipients. A transfer is allowed, refused, or held for a review.
- Every decision is saved with the rules that fired and the numbers they saw, so a reviewer can see why.
- A transfer is checked once, however often it's retried, and counts once towards the limits. One that fails doesn't count. Of many sent at once, exactly as many as the limit allows go through.
- Nobody can review a transfer they send or receive. A review nobody answers expires, and the money goes back.

**Reliable services**
- Transactional outbox with a relay to NATS JetStream: no lost events, and no events about money that never moved.
- gRPC with deadlines, a retry budget, and retries only on calls that are safe to repeat.
- Statements and reports have their own database connections, so they can't use up the ones payments need.
- Ordered graceful shutdown, and time limits on servers and calls.
- Liveness on `/healthz`, and readiness on `/readyz`, which names the dependency that is down.

**Webhooks**
- Signed the [Standard Webhooks](https://www.standardwebhooks.com) way, so receivers can use its ready-made libraries. A secret is shown once and saved encrypted. After it is replaced, the old one keeps signing for a while too.
- Never sent to a private address, this computer or a cloud's metadata service. The check is on the address of every connection, after DNS, and redirects are not followed.
- Each endpoint gets a few deliveries at a time, and only one while it is failing, so a slow server holds up nobody else.
- An endpoint that fails for a day is turned off, and its owner can see why. Its deliveries wait, and go out when it is turned on again.

**A safe edge**
- Token-bucket rate limits in Redis, shared by every gateway: per IP on login, per user after it.
- Ed25519 access tokens that each service verifies by itself.
- Refresh tokens that work once. Reusing an old one revokes the session.
- Sign-ins that fail too often have to wait, by account and by address.
- Argon2id passwords, with a limit on how many are hashed at a time.

**Nobody trusted for being inside**
- Mutual TLS between the services, with a list of who may call what.
- Each service has its own Postgres role, which can't change the schema, the ledger or the audit log.
- An audit log of sign-ins, roles, reviews and settlement files, where every record has the hash of the one before it.
- Certificates and signing keys that can be replaced while everything runs.

**Easy to operate**
- Structured logs, with one request ID and trace ID followed across HTTP and gRPC.
- One error format for the whole API. Internal details go to the logs, not to clients.
- Settings checked at startup, with every problem reported at once.
- One OpenTelemetry trace per request, across HTTP, gRPC, the outbox and NATS, up to the email it causes.
- Prometheus metrics and a Grafana dashboard: traffic, errors, latency, transfers and how long they take, queues, and database connections.
- A Go profiler in every service, for the ops certificate only.
- A load test that fails when we are too slow, and then checks that every transfer and the money it moved agree.
- Migrations are built into each service, which can apply them as a separate step with `-migrate`.
- Images with no shell that run as a non-root user on a read-only filesystem. CI scans them for known vulnerabilities and lists what's inside.

**Built with** Go, PostgreSQL (pgx, sqlc), Redis, NATS JetStream, gRPC (buf), OpenTelemetry, Prometheus, Grafana and Docker Compose.

## Run it

You need Go 1.27+, Docker and Make. `make keys` makes the signing keys and the certificates, and keeps the ones you have.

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

This builds the images and starts all six services beside Postgres and the rest, with the gateway on http://localhost:8090. Only the gateway has a port on your computer, so `make run-all` can run at the same time, on the same databases. `make compose-down` stops the services and leaves the rest running. A plain `docker compose up -d` never starts them.

For more copies of a service: `make compose-up SCALE=wallet=3`, or `SCALE="wallet=3 transfer=2"`. Use make for this, not `docker compose` itself: on Linux, the containers can only read your keys if they run as you, and make takes care of that.

The containers read the settings in `.env` too, except for addresses, URLs of our own services and file names, which are different inside.

### From an older version

`git pull`, then `make run-all`: it makes the certificates, and your `.env` and data keep working. Each service then warns that it signs in to Postgres as a superuser. To give them their own roles, copy the `*_DB_PASSWD`, `*_DATABASE_URL` and `*_OWNER_DATABASE_URL` lines from `.env.example`. `TRANSFER_REVIEWERS` is gone: use `make grant-role`.

## Health and migrations

These answer in plain HTTP on the port with the metrics: 9080 for the gateway, 8081 for the wallet, 8082 for auth, 8083 for transfer, 8084 for notification and 8085 for webhook. Nothing else is on those ports.

| Path | Fails when | Use it to |
|---|---|---|
| `/healthz` | the process doesn't answer | restart it |
| `/readyz` | a dependency it can't work without is down, or it is shutting down | stop sending it traffic |

```json
{"status":"ready","checks":{"nats":"up","postgres":"up","redis":"down"}}
```

This wallet still works without Redis, so it stays ready. The reason something is down is in the logs only. A probe can take 2 seconds to answer, so give it a timeout of 3 or more.

Each service also has two flags: `-healthcheck` exits 0 if the running service is ready, and `-migrate` applies the migrations and exits. The gateway has no database, so it has no `-migrate`. The others need only their two database URLs for it.

| Setting | Default | What it does |
|---|---|---|
| `AUTH_OWNER_DATABASE_URL`, and the same for `WALLET`, `TRANSFER`, `NOTIFICATION` and `WEBHOOK` | the same as `*_DATABASE_URL` | who runs the migrations and owns the tables |
| `MIGRATE_ON_START` | `true` in dev, `false` in prod | apply migrations at startup, and create the database if there is none. When it's off, a service refuses to start on a database that is behind |
| `AUTH_DRAIN_DELAY`, `WALLET_DRAIN_DELAY`, `TRANSFER_DRAIN_DELAY`, `NOTIFICATION_DRAIN_DELAY`, `WEBHOOK_DRAIN_DELAY`, `GATEWAY_DRAIN_DELAY` | `0s` | how long `/readyz` fails before the servers stop, so load balancers can notice |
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

### Convert dollars to riel

Open a riel wallet, then ask for a price for $20. A quote belongs to you, lasts 30 seconds and works once:

```bash
RIEL=$(curl -s $API/v1/wallets -H "Authorization: Bearer $TOKEN" -H "$JSON" \
  -d '{"currency":"KHR"}' | jq -r .id)
QUOTE=$(curl -s $API/v1/fx/quotes -H "Authorization: Bearer $TOKEN" -H "$JSON" \
  -d "{\"from\":\"$WALLET\",\"to\":\"$RIEL\",\"sell_amount\":2000}" | tee /dev/stderr | jq -r .id)
curl -s $API/v1/fx/conversions -H "Authorization: Bearer $TOKEN" -H "$JSON" \
  -H "Idempotency-Key: $QUOTE" -d "{\"quote_id\":\"$QUOTE\"}"
```

The quote shows both things you pay for. All amounts are in minor units:

| Field | Here | Meaning |
|---|---|---|
| `sell` | 2000 USD | what is converted, $20.00 |
| `fee` | 10 USD | our fee, added to `sell` |
| `total` | 2010 USD | what leaves the dollar wallet |
| `buy` | 8004937 KHR | what reaches the riel wallet, 80,049.37 KHR |
| `spread` | 20063 KHR | how much more the `mid` rate would have given |
| `rate` | `mid` 4012.5, `customer` 4002.46875 | riel for one dollar, before and after the spread |

Send `buy_amount` instead of `sell_amount` to receive an exact amount.

### Download a statement

```bash
TODAY=$(date -u +%F)
curl -s "$API/v1/wallets/$WALLET/statement.csv?from=$TODAY&to=$TODAY" -H "Authorization: Bearer $TOKEN"
```

```
date,description,amount,balance,currency,transaction_id
2026-01-02T00:00:00Z,opening balance,,0.00,USD,
2026-01-02T09:29:45Z,deposit,50.00,50.00,USD,b1279d77-7ea0-4d57-806a-023083d3f0d7
2026-01-03T00:00:00Z,closing balance,,50.00,USD,
```

`from` and `to` are days in UTC, both included, up to a year. A statement with no closing balance was cut off, so download it again. A description that a spreadsheet could run as a formula gets a `'` in front.

## Exchange rates

By default the wallet uses one made-up rate, 4012.5 KHR to the dollar, and calls nobody. That is for development: with `APP_ENV=prod` and no `WALLET_FX_RATES_URL`, it refuses to quote. A rates URL must answer with the time its rates were set:

```json
{"base": "USD", "as_of": "2026-01-02T15:04:05Z", "rates": {"KHR": "4012.5"}}
```

The wallet asks at most every 30 seconds. If the source stops answering, the last rates are used until they are too old, then the fallback is tried, and then quotes are refused with `rate_unavailable`.

| Setting | Default | What it does |
|---|---|---|
| `WALLET_FX_RATES_URL` | | where to read rates. It must be `https` in prod |
| `WALLET_FX_FALLBACK_URL` | | asked when the first has no fresh rate |
| `WALLET_FX_MAX_RATE_AGE` | `1h` | rates older than this are refused |
| `WALLET_FX_QUOTE_TTL` | `30s` | how long a quote lasts, up to `15m` |
| `WALLET_FX_SPREAD_BPS` | `25` | the spread, in hundredths of a percent |
| `WALLET_FX_FEE_BPS` | `50` | the fee, in hundredths of a percent |

Riel have two decimal places here, as in ISO 4217, so 100 is 1.00 KHR. The ledger and the emails already worked that way, even though shops use whole riel. One operation can move at most $1,000,000 or 4,000,000,000 riel.

In the ledger, a conversion is two entries in each currency, and two more for the fee. The `fx` accounts take what customers sell and pay what they buy, so they hold our position and the spread. Fees go to `fx_fees`.

## Webhooks

A webhook to your own computer is refused unless you allow it, so put this in `.env`, as `.env.example` does, and restart `make run-all`:

```bash
WEBHOOK_ALLOW_PRIVATE_ADDRESSES=true
```

Create an endpoint with the token and wallet from [Try it](#try-it), and keep the secret. It is shown only this once:

```bash
HOOK=$(curl -s $API/v1/webhooks/endpoints -H "Authorization: Bearer $TOKEN" -H "$JSON" \
  -d '{"url":"http://localhost:8099/webhooks","event_types":["wallet.deposit.completed.v1","transfer.completed.v1"]}')
ENDPOINT=$(echo "$HOOK" | jq -r .id)
echo "$HOOK" | jq -r .secret
```

In another terminal, start a server that checks every signature and skips repeats, then send it a test:

```bash
make run-webhook-receiver WEBHOOK_SECRET=whsec_...
curl -s -X POST $API/v1/webhooks/endpoints/$ENDPOINT/ping -H "Authorization: Bearer $TOKEN"
curl -s $API/v1/webhooks/endpoints/$ENDPOINT/deliveries -H "Authorization: Bearer $TOKEN"
```

`FLAGS="-answer 503"` makes the receiver broken, and `FLAGS="-delay 30s"` makes it dead. With `make compose-up`, use `http://host.docker.internal:8099/webhooks` as the URL and add `FLAGS="-addr 0.0.0.0:8099"`.

| Event | Who gets it |
|---|---|
| `transfer.completed.v1`, `transfer.failed.v1` | the user who sent the money |
| `transfer.review_required.v1` | the user whose transfer waits for a person. `completed` or `failed` follows |
| `transfer.refunded.v1` | the user who gave the money back |
| `wallet.transfer.received.v1` | the user who got it. For a refund, `refund_of` is the original transfer |
| `wallet.deposit.completed.v1` | the owner of the wallet |
| `wallet.conversion.completed.v1` | the user who converted |

A receiver answers with any 2xx within the time limit. The same event can arrive twice, always with the same `Webhook-Id`, and events can arrive out of order. An answer of `410 Gone` turns the endpoint off at once.

| Setting | Default | What it does |
|---|---|---|
| `WEBHOOK_DATABASE_URL` | required | with an older `.env`, `make run-webhook` uses the notification service's server and login |
| `WEBHOOK_NATS_URL` | `nats://localhost:4222` | where events come from |
| `WEBHOOK_AUTH_PUBLIC_KEY_FILE` | `secrets/auth_ed25519.pub.pem` | checks access tokens |
| `WEBHOOK_SECRET_KEY_FILE` | `secrets/webhook.key` | encrypts signing secrets: 32 bytes in base64, made by `make keys`. Without this key, the saved secrets are lost |
| `WEBHOOK_ALLOW_PRIVATE_ADDRESSES` | `false` | also allows `http`, this computer and private networks. Refused when `APP_ENV` is `prod` |
| `WEBHOOK_TIMEOUT` | `10s` | how long a receiver has to answer, at most 30 seconds |
| `WEBHOOK_RETRY_SCHEDULE` | `5s,5m,30m,2h,5h,10h,10h` | the wait before each retry |
| `WEBHOOK_DISABLE_AFTER` | `24h` | how long every attempt has to fail, at least 5 in a row, before the endpoint is turned off |
| `WEBHOOK_MAX_ENDPOINTS` | `10` | endpoints for each user |
| `WEBHOOK_SECRET_OVERLAP` | `24h` | how long a replaced secret keeps signing. `overlap_seconds` in the request changes it, and 0 ends the old one now |
| `WEBHOOK_CONCURRENCY`, `WEBHOOK_ENDPOINT_CONCURRENCY` | `200`, `4` | deliveries at once from each copy, and to one endpoint |
| `WEBHOOK_RETENTION` | `720h` | how long the delivery log is kept, waiting deliveries included |
| `GATEWAY_WEBHOOK_ADDR` | `localhost:9085` | where the gateway finds the service |

`WEBHOOK_HTTP_ADDR`, `WEBHOOK_DB_MAX_CONNS` and `WEBHOOK_SHUTDOWN_TIMEOUT` work like the other services' settings.

## Refunds and reviews

The receiver of a completed transfer can give back all of it, with an empty `{}`, or a part of it:

```bash
curl -s $API/v1/transfers/$TRANSFER/refunds \
  -H "Authorization: Bearer $TOKEN" -H "$JSON" -H "Idempotency-Key: refund-1" -d '{"amount":500}'
```

`GET /v1/transfers/{id}` then shows how much was `refunded`. Refunds aren't checked for risk, and don't use up the receiver's limits.

A risky transfer answers `202` with the status `in_review`, and its money waits on hold. Reviewers work on a port of the transfer service that the gateway never forwards to. They need the `ops` certificate, and a user with the reviewer role:

```bash
make grant-role ROLE=reviewer EMAIL=dana@example.com
```

Dana signs in after that, and her access token goes in `OPS_TOKEN`. `cmd/ops` is a small curl that shows the certificate:

```bash
export OPS_TOKEN=...
REVIEWS=https://localhost:9093/internal
go run ./cmd/ops transfer $REVIEWS/reviews
go run ./cmd/ops -d '{"note":"Called Alice"}' transfer $REVIEWS/transfers/$TRANSFER/approve
```

`make revoke-role` takes the role away. It is in the access token, so it can still work for the 15 minutes that one lives.

| Internal path | What it does |
|---|---|
| `GET /internal/reviews` | the transfers waiting, the ones that expire first in front (`limit`) |
| `GET /internal/transfers/{id}` | one transfer, with every decision about it |
| `POST /internal/transfers/{id}/approve` | let it through. Needs a `note` that says why |
| `POST /internal/transfers/{id}/reject` | give the money back. Needs a `note` too |

| Setting | Default | What it does |
|---|---|---|
| `TRANSFER_INTERNAL_ADDR` | `:9093` | where the review API listens |
| `TRANSFER_REVIEW_TIMEOUT` | `24h` | how long a review can wait before the transfer fails |
| `TRANSFER_RISK_MAX_COUNT` | `10` | transfers in the count window. One more is refused |
| `TRANSFER_RISK_COUNT_WINDOW` | `10m` | the count window |
| `TRANSFER_RISK_MAX_AMOUNT` | `200000` | sent in the amount window, in US cents. More needs a review |
| `TRANSFER_RISK_AMOUNT_WINDOW` | `24h` | the amount window |
| `TRANSFER_RISK_REVIEW_ABOVE` | `100000` | one transfer this big needs a review |
| `TRANSFER_RISK_FIRST_TIME_ABOVE` | `25000` | the most a new wallet or a new recipient gets without a review |
| `TRANSFER_RISK_NEW_WALLET_AGE` | `24h` | a wallet younger than this is new |
| `TRANSFER_RISK_USD_RATES` | `KHR=4000` | units of each currency in a US dollar, only for these limits. A currency that isn't here needs a review |
| `TRANSFER_REDIS_URL` | `redis://localhost:6379/0` | where the counting happens |

## Security

### Between the services

Every service has a certificate with its name in it, in `secrets/tls`, from a CA that `make keys` makes and whose private key it then forgets. Both sides of a call check the other's. A certificate isn't enough: each API lists who may call what.

| API | Port | Who may call it |
|---|---|---|
| auth, `/v1/auth/` | 9082 | gateway |
| auth, `/internal/users/{id}` | 9082 | notification |
| wallet, gRPC | 9081 | gateway. For holds, only transfer |
| wallet, statements | 9091 | gateway |
| transfer, gRPC | 9083 | gateway |
| transfer, reviews | 9093 | ops, with a reviewer's token |
| webhook | 9085 | gateway |
| the profiler, `/internal/debug/pprof/` | 9082, 9084, 9085, 9088, 9091, 9093 | ops |

`make certs` makes new certificates, also while the services run: they first learn to trust the new CA, and get their certificates from it a few seconds later. They read the files again within 2 seconds. A few seconds after that they stop trusting the old CA, so this is also what to do when a certificate is stolen: 2 seconds after `make certs` ends, nobody can connect with the old ones any more. A connection that was open already is closed after 10 minutes. An alert fires two weeks before one expires. Postgres, Redis and NATS don't use TLS here yet, and Redis and NATS have no logins: see [Not done yet](#not-done-yet).

`make rotate-keys` replaces the keys that sign tokens in the same way. Tokens carry the ID of their key, so the ones from the old key work until they expire. If a key was stolen, `make rotate-keys FLAGS=-revoke` refuses them at once, and everyone gets a new token with their refresh token.

| Setting | Default | What it does |
|---|---|---|
| `AUTH_TLS_DIR`, and the same for the other five | `secrets/tls/auth` | the directory with `ca.pem`, `cert.pem` and `key.pem` |
| `AUTH_INTERNAL_ADDR` | `:9082` | where auth's API listens |
| `WALLET_INTERNAL_ADDR` | `:9091` | where the wallet's HTTP API listens |
| `WEBHOOK_INTERNAL_ADDR` | `:9085` | where webhook's API listens |
| `GATEWAY_INTERNAL_ADDR`, `NOTIFICATION_INTERNAL_ADDR` | `:9088`, `:9084` | where their profilers listen. They have no internal API |
| `GATEWAY_AUTH_ADDR`, `NOTIFICATION_AUTH_ADDR` | `localhost:9082` | where they find auth |

### Signing in

After 5 failures on one account, or 50 from one address, the next try has to wait 30 seconds, then a minute, and so on up to 15 minutes. The answer is `429` with `Retry-After`, the right password doesn't help, and an account that doesn't exist answers the same. Signing in clears the account's count, and so does an hour without failures. Someone can keep a stranger's account waiting this way, but the sessions its owner has already keep working. Registering still says if an email is taken.

If the gateway is behind a load balancer, list its networks in `GATEWAY_TRUSTED_PROXIES`. Only then does the gateway read the client's address from `X-Forwarded-For`, from the end, up to the first address that isn't yours. What a client writes in it itself is ignored. The limits count an IPv6 /64 as one address.

| Setting | Default | What it does |
|---|---|---|
| `AUTH_LOGIN_ACCOUNT_FAILURES` | `5` | failures on one account before a wait |
| `AUTH_LOGIN_ADDRESS_FAILURES` | `50` | failures from one address before a wait |
| `GATEWAY_TRUSTED_PROXIES` | nobody | networks like `10.0.0.0/8`, separated by commas |

### In the database

Each service signs in as `<service>_app`. The migrations make the role and say what it may do. The first start gives it the password in `*_DATABASE_URL`, and changes it if you do. Use only letters, digits and hyphens in it, because it is part of a URL: `openssl rand -hex 24` makes a good one. It can't reach another service's database, change a table, or change or delete anything in the ledger or the audit log. Auth can't even give a user a role: `make grant-role` signs in as the owner.

### The audit log

Auth, transfer and wallet each write one, in the same transaction as what happened: sign-ins that worked or failed, reused tokens, roles, reviews, and settlement files.

| Command | What it does |
|---|---|
| `make audit-log SERVICE=auth` | the last 20 records |
| `make verify-audit SERVICE=auth` | checks every hash, and names the first record that is wrong |

Someone who owns the database could still rewrite the whole log, or cut off its end. So the check prints a line to keep somewhere else. Give it back next time, and it finds that too: `make verify-audit SERVICE=auth HEAD=32:76e3...`

## Jobs and checks

| Job | When | What it does |
|---|---|---|
| `reconcile` | every day at 02:00 UTC | checks the books, and changes nothing |
| `balances` | every 5 minutes | stores every wallet's balance, so reading one adds up only what came later |
| `retention` | every hour | deletes published events after 7 days, unused quotes a day after they expire, expired idempotency keys, and job history after 90 days. Never the ledger |

These are the wallet's. The transfer service has a `retention` job of its own, for its published events and job history.

The copies of a service pick one leader with a Postgres lock, and only the leader runs jobs. If it loses the connection that holds the lock, it stops its job and another copy runs it again. That connection must go straight to Postgres, or through a proxy that doesn't share connections. A job that fails is tried 3 times, a minute apart. If a job was missed, only its latest run is made up. A new database counts as a missed run, so every job runs the first time a service starts.

| Command | What it does |
|---|---|
| `make run-job JOB=reconcile` | runs a job now, unless it is already running. Add `SERVICE=transfer` for the transfer service's |
| `make job-runs` | the last 10 runs of each job, and how each one ended. `SERVICE=transfer` works here too |
| `make books` | waits for the work in progress, then checks that no transfer is stuck, that every transfer matches its hold in the wallet, also while it waits for a review, and everything `reconcile` checks |
| `make reconciliation` | what the last check of the books found |
| `make trial-balance DAY=2026-01-02` | every ledger account up to the end of a day, as CSV |

`reconcile` looks for:

| Check | What is wrong |
|---|---|
| `trial_balance`, `unbalanced_transaction` | debits and credits differ, in all or in one transaction |
| `overdrawn_wallet` | a customer has less than nothing |
| `stored_balance` | a stored balance isn't the sum of its entries. Empty `balance_snapshots` as the owner, and the next `balances` job makes them again |
| `holds_account` | it isn't the sum of the open holds |
| `refunds_too_big` | more was refunded than was paid |
| `fx_position`, `fx_fees` | they aren't what the used quotes say |
| `settlement_missing` | we have a deposit the provider didn't report, for more than two days |
| `settlement_extra` | the provider was paid, and we have no deposit |
| `settlement_different` | the amount or currency differs, or it was paid twice |

### Compare with the payment provider

There is no real provider yet, so `make provider-file` writes the file one would send, from the deposits in the ledger. Before you import it, change an amount or delete a line to see what the check finds.

```bash
make provider-file DAY=2026-01-02
make import-settlement FILE=settlement.csv
```

```
provider_ref,reference,amount,currency,paid_at
pay_b1279d777ea04d57806a0230,b1279d77-7ea0-4d57-806a-023083d3f0d7,5000,USD,2026-01-02T09:29:45Z
```

`reference` is our transaction ID, and `amount` is in minor units. A file is for one UTC day, and is saved whole or not at all. Import a day after it has ended: a deposit made after the file was written looks missing. A payment can turn up in a later file, and then it is no longer missing. A second payment for an old deposit is reported with the file it is in. A file that changes a payment already imported is refused. An empty file needs `DAY`.

| Setting | Default | What it does |
|---|---|---|
| `WALLET_RECONCILE_EVERY` | `24h` | how often to check the books |
| `WALLET_RECONCILE_AT` | `2h` | how long after midnight UTC |
| `WALLET_BALANCES_EVERY` | `5m` | how often to store the balances, at least `1s` |
| `WALLET_DB_REPORT_CONNS` | `4` | database connections for statements and reports, on top of `WALLET_DB_MAX_CONNS` (`10`) |
| `WALLET_OUTBOX_RETENTION`, `TRANSFER_OUTBOX_RETENTION` | `168h` | how long published events are kept, at least `1h` |
| `GATEWAY_WALLET_HTTP_ADDR` | `localhost:9091` | where the gateway gets statements |

## See what it's doing

| Open | To see |
|---|---|
| http://localhost:16686 | Jaeger: search for the `gateway` service, then open a `POST /v1/transfers` trace |
| http://localhost:3000/d/cnpg | Grafana: the dashboard |
| http://localhost:9090 | Prometheus: the raw metrics |
| http://localhost:9090/alerts | The alerts: a service is down, too many errors, stuck transfers, stuck events, requests that wait for a database connection, late webhooks, webhooks that fail for nearly every user, a certificate that expires, password guessing on one account or on many, no exchange rate, a problem in the books, a failed or late job, unsent emails, expired reviews |

`sh scripts/traffic.sh` sends steady requests, so the charts have something to show. It uses port 8080; for the containers, run it with `API=http://localhost:8090`. Jaeger stays empty until the Go services run. Every log line in a request has a `trace_id` you can paste into Jaeger.

### Find out why it's slow

| Command | What it shows |
|---|---|
| `make slow-queries` | the queries that took the most time, in every database. If Postgres has run since before this command existed, run `docker compose up -d` first |
| `make profile SERVICE=wallet` | which functions of a service use the CPU, over 10 seconds. `KIND=heap`, `allocs` and `goroutine` show memory and waiting. For `make run-all`: the containers don't publish these ports |
| `make bench` | the wallet with two years of history, 1.45 million entries, in a throwaway database |
| `make loadtest` | up to 40 transfers a second through the running services |

What `make bench` said before and after balances were stored, on one desktop computer with Postgres in Docker. The busy wallet has 105,000 deposits:

| | Adding up every entry | Now |
|---|---|---|
| Balance of the busy wallet | 36 ms | 0.3 ms |
| Hold and release on it | 42 ms | 5.5 ms |
| Its statement for last month | 84 ms | about 20 ms |
| Its statement for a month two years ago | 12 ms | 25 ms |
| `reconcile` | 2.5 s | 1.9 s |
| A deposit | 0.3 ms | 0.3 ms |

The load test uses new wallets with a few entries each, so it is as fast as before: half the transfers take under 40 ms, and 99% under 80 ms.

## API

| Method and path | What it does | Needs |
|---|---|---|
| `POST /v1/auth/register` | create an account | |
| `POST /v1/auth/login` | get an access token and a refresh token. After too many failures, `429` with `Retry-After` | |
| `POST /v1/auth/refresh` | swap a refresh token for new tokens | |
| `POST /v1/auth/logout` | end the session | |
| `GET /v1/auth/me` | the current user and their roles | token |
| `POST /v1/wallets` | open a wallet, in USD or KHR | token |
| `GET /v1/wallets/{id}` | one wallet | token |
| `GET /v1/wallets/{id}/balance` | its balance | token |
| `GET /v1/wallets/{id}/entries` | its history, in pages (`limit`, `cursor`) | token |
| `GET /v1/wallets/{id}/statement.csv` | a statement for some days (`from`, `to`) | token |
| `POST /v1/wallets/{id}/deposits` | add money, in the wallet's own currency | token, `Idempotency-Key` |
| `POST /v1/fx/quotes` | a price for converting between two of your wallets | token |
| `GET /v1/fx/quotes/{id}` | one quote: `open`, `used` or `expired` | token |
| `POST /v1/fx/conversions` | use a quote | token, `Idempotency-Key` |
| `POST /v1/transfers` | move money to another wallet. `202` means a person has to approve it first | token, `Idempotency-Key` |
| `GET /v1/transfers` | the transfers you sent, in pages (`status`, `direction=received`, `limit`, `cursor`) | token |
| `GET /v1/transfers/{id}` | one transfer, for its sender, and for its receiver once it's completed | token |
| `POST /v1/transfers/{id}/refunds` | give back a transfer you received (`amount`, or everything that's left) | token, `Idempotency-Key` |
| `GET /v1/limits` | your transfer limits, and what's left of them | token |
| `POST /v1/webhooks/endpoints` | add an endpoint (`url`, `event_types`) and get its secret | token |
| `GET /v1/webhooks/endpoints` | your endpoints, and why one is off | token |
| `GET`, `PATCH`, `DELETE /v1/webhooks/endpoints/{id}` | see, change or remove one | token |
| `POST /v1/webhooks/endpoints/{id}/ping` | send a test delivery | token |
| `POST /v1/webhooks/endpoints/{id}/rotate-secret` | get a new secret (`overlap_seconds`) | token |
| `POST /v1/webhooks/endpoints/{id}/enable` | turn it on again, and send what waited | token |
| `GET /v1/webhooks/endpoints/{id}/deliveries` | its log, in pages (`limit`, `cursor`, `state`) | token |
| `GET /v1/webhooks/deliveries/{id}` | one delivery: its body and every attempt | token |
| `POST /v1/webhooks/deliveries/{id}/replay` | send it again | token |

## Project layout

```
cmd/                 one small main per program: the services, and tools for keys, certificates, checking the books and calling internal APIs
internal/
  auth/              accounts, passwords, tokens
  fx/                exchange rates, spread, fees and rounding
  gateway/           routes, proxy, rate limits, CORS
  notification/      transfer emails, retries and dead letters
  transfer/          the transfer saga, reviews, refunds, its worker and gRPC server
    risk/            rules, limits and the counting in Redis
  wallet/            ledger, holds, conversions, statements, checks, REST and gRPC servers
    walletclient/    gRPC client with deadlines and retries
    walletevents/    the events other services can read
  webhook/           endpoints, secrets, deliveries and the worker that sends them
    signature/       signs and checks webhooks
  platform/          shared pieces: errors, logging, mutual TLS, tokens, the audit log, health checks, migrations, idempotency, outbox, scheduled jobs, the profiler, test containers, ...
db/                  migrations, built into the services, and SQL queries
proto/               gRPC contracts
gen/                 code generated by buf
deploy/              Postgres, Prometheus and Grafana settings
e2e/                 starts every service, and uses them like a client
loadtest/            k6 load test
scripts/             steady traffic, and the pretend provider's file
Dockerfile           one for all six services
.github/workflows/   CI
```

`make generate` rebuilds the sqlc and gRPC code. `make migrate-new SERVICE=wallet name=add_something` starts a migration; it and `make migrate-down` need [golang-migrate](https://github.com/golang-migrate/migrate). Tests:

| Command | What it runs |
|---|---|
| `make test` | the fast tests, without Docker |
| `make test-integration` | every test, on throwaway containers |
| `make e2e` | only the end-to-end test: it builds and starts all six services with their own keys and databases, then signs up, deposits, transfers, refunds, converts, and checks the webhook, the emails and the books. `make test-integration` runs it too |
| `make test-race` | the same, under the race detector |
| `make cover` | the same, with test coverage |
| `make lint` | gofmt, vet, staticcheck and buf lint |
| `make vulncheck` | known vulnerabilities in code we call. CI also runs it every morning |
| `make test-alerts` | the Prometheus config and alert rules |
| `make images scan` | builds the images, writes an SBOM for each to `dist/`, and fails on a serious vulnerability that has a fix. The first run downloads a database of about 5 GB, kept in the `cnpg-grype-db` volume |
| `make fuzz` | random page cursors, for 20 seconds |
| `make loadtest` | 90 seconds of transfers through the running services, then a check of the books. Start the services with `GATEWAY_IP_LIMIT=1000` and `TRANSFER_RISK_MAX_COUNT=1000`, or in containers with `make loadtest-up`, and add `BASE_URL=http://host.docker.internal:8090`. `PROFILE=smoke` takes 20 seconds, and is what CI runs |
| `make bench` | the benchmarks, on two years of history |

## Not done yet

- Deposits from a real payment provider. For now, any user can fund their own wallet.
- TLS to Postgres, Redis and NATS.
- Logins for NATS and Redis. Whoever can reach NATS can publish an event that never happened, like a deposit, and the webhook service then signs it and sends it to the user's server. Whoever can reach Redis can change what the rate limits and risk limits count, and the saved responses. Compose opens their ports only on this computer, but every program and container on it can use them.
- Checking that an email address belongs to whoever registers it. Until then, registering shows which addresses have an account.
- A second factor for reviewers.
