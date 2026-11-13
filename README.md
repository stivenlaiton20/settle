# settle

A double-entry ledger service for marketplaces, written in Go.

It keeps balances for buyers, sellers and the platform, moves money between
them, and splits a payment between several parties without losing a cent to
rounding. Every write is idempotent, every balance is the sum of immutable
entries, and the books always add up to zero.

| | |
| --- | --- |
| Language | Go 1.26 |
| HTTP | Gin |
| Storage | PostgreSQL 18, pgx |
| Observability | Prometheus metrics, structured logs with request ids |
| Delivery | Multi-stage Docker image, Kubernetes manifests with Kustomize, GitHub Actions |

## Run it

No Docker and no database to install. One command starts an embedded
PostgreSQL, applies the migrations, loads a small marketplace and serves the
API:

```bash
go run ./cmd/settle-dev
```

Then open <http://127.0.0.1:8080/docs>, press **Authorize** and enter
`dev-key`. The first run unpacks PostgreSQL and takes about a minute; after
that it starts in a few seconds. Data is kept in `.dev/` between runs.

With Docker instead:

```bash
docker compose up --build
```

## What it does

Money enters through a **system** account, which stands for the world outside
the ledger and is the only kind of account allowed to go negative. Everything
else is a **customer** account and can never be overdrawn.

```bash
KEY="Authorization: Bearer dev-key"
API=http://127.0.0.1:8080/v1

# A buyer pays 84.99 for an order. It is split 88 / 7 / 5 between the seller,
# the courier and the platform fee.
curl -X POST $API/settlements -H "$KEY" \
  -H "Idempotency-Key: order-2001:settle" \
  -H "Content-Type: application/json" \
  -d '{
    "source_account_id": "<buyer>",
    "amount": 8499,
    "currency": "USD",
    "reference": "order-2001",
    "splits": [
      {"account_id": "<seller>",  "weight": 88},
      {"account_id": "<courier>", "weight": 7},
      {"account_id": "<fees>",    "weight": 5}
    ]
  }'
```

The seller is credited 74.80, the courier 5.95 and the platform 4.24. Those
add up to exactly 84.99: the division leaves a remainder of two cents, and
they are handed to the first parties instead of being rounded away.

Send the same request again and the response is `200` with
`Idempotent-Replayed: true` and the transfer recorded the first time. Nothing
moves twice.

| Endpoint | |
| --- | --- |
| `POST /v1/accounts` | Open an account |
| `GET /v1/accounts` | List accounts, paged by cursor |
| `GET /v1/accounts/{id}` | Read an account and its balance |
| `GET /v1/accounts/{id}/entries` | Statement, newest first, with the running balance |
| `POST /v1/transfers` | Move money between two accounts |
| `POST /v1/settlements` | Pay one amount out to several accounts by weight |
| `POST /v1/transfers/{id}/reversal` | Record the mirror image of a transfer |
| `GET /v1/transfers/{id}` | Read a transfer and its entries |

The full contract is in [`internal/httpapi/openapi.yaml`](internal/httpapi/openapi.yaml).

## Design

### The layers

```
cmd/settle            production entry point: serve, migrate
cmd/settle-dev        the same service with an embedded database and sample data
internal/money        exact amounts: integer minor units, currency inside the value
internal/ledger       the rules: what balances, what an account may do
internal/postgres     the mechanics: locks, transactions, migrations
internal/httpapi      translation between JSON and the ledger
internal/outbox       relays committed events to an HTTP sink
internal/app          wiring and the shutdown sequence
```

`ledger` imports nothing but `money`. It defines the `Store` interface it
needs, and `postgres` implements it. The store locks rows and hands them to
`Posting.Apply`; whether the posting is allowed is decided by the ledger, on
plain values, where it can be tested without a database.

### Decisions worth explaining

**Amounts are integers.** `money.Money` is a count of minor units with the
currency inside the value. Adding USD to COP is an error, not a number.
Overflow is checked on every operation.

**A posting cannot exist unless it balances.** `ledger.Posting` has private
fields and one constructor. Code that receives a posting does not validate it
again, and the store has no way to write one that is unbalanced.

**The database enforces the same rules again.** A deferred constraint trigger
rejects at commit any transfer whose entries do not sum to zero. A check
constraint rejects a negative customer balance. Triggers reject `UPDATE`,
`DELETE` and `TRUNCATE` on entries. The application never trips them; they are
there for the day someone opens `psql`. [`guards_test.go`](internal/postgres/guards_test.go)
goes around the application to prove each one fires.

**Idempotency has no separate lookup to race with.** The transfer row carries
the idempotency key under a unique index and is inserted first. A concurrent
request with the same key blocks on that index until the first one commits or
rolls back, then either replays it or proceeds. A request that is refused
rolls its row back with everything else, so its key can be retried once the
cause is fixed. A fingerprint of the request is stored with the key: the same
key with different content is a `409`, not a silent replay of something else.

**Locks are taken in a fixed order.** Every transaction locks the accounts it
touches in ascending id order. Two transfers moving money between the same
pair of accounts in opposite directions queue behind each other instead of
deadlocking. `TestConcurrentTransfersConserveMoney` runs that pattern from
twelve goroutines and then checks that no balance went negative, that the
customer balances still sum to what was deposited, and that the whole ledger
sums to zero.

**Events use a transactional outbox.** The event describing a transfer is
written in the same transaction as the transfer and relayed afterwards, so an
event exists if and only if the transfer does. Delivery is at least once;
consumers deduplicate on the event id. The relay claims rows with
`FOR UPDATE SKIP LOCKED`, so any number of replicas can run it without
electing a leader.

**Health checks and metrics live on a second port.** `/healthz`, `/readyz`
and `/metrics` are served on `:9090` and are absent from the Kubernetes
Service, so an ingress rule cannot expose them by mistake. Liveness does not
check the database: if it did, a database outage would restart every replica
in a loop.

**Shutdown loses no requests.** On `SIGTERM` the service first reports not
ready and keeps serving while load balancers notice, then stops accepting
connections and lets in-flight requests finish, then stops the relay.

### Errors

Errors are [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) problem
documents with a stable `code` to branch on and the request id:

```json
{
  "type": "about:blank",
  "title": "Insufficient funds",
  "status": 422,
  "code": "insufficient_funds",
  "detail": "insufficient funds: account 0198c0de-…",
  "request_id": "4b93d2a0-0880-4662-ba2a-149739523e0a"
}
```

Unknown JSON fields are rejected. A misspelled field in a request that moves
money should fail loudly rather than be ignored.

## Tests

```bash
go test ./...
```

The integration tests start a real PostgreSQL as a child process and give
each test its own database. There is no mock of the store: the behaviour
under test is row locking, deferred triggers and unique indexes, and a fake
would only prove that the fake works.

| Package | What is covered |
| --- | --- |
| `money` | Arithmetic, overflow, and a property test that allocation conserves the total |
| `ledger` | Posting validation, overdraft rules, settlement rounding, reversals |
| `postgres` | Idempotency under concurrency, lock ordering, the database guards, concurrent migrations, the outbox |
| `httpapi` | Status codes, problem documents, pagination, auth, a transfer timing out behind a lock, and that the OpenAPI document lists exactly the routes that exist |
| `outbox` | The HTTP sink and the relay loop |

## Deploying

The image is built by [`Dockerfile`](Dockerfile): a static binary on
distroless, running as a non-root user with no shell.

Kubernetes manifests are in [`deploy/k8s`](deploy/k8s), as a Kustomize base
with two overlays:

```bash
# A complete local environment, including a PostgreSQL pod.
kubectl apply -k deploy/k8s/overlays/local

# Production. Expects a Secret named settle-secrets; see the overlay.
kubectl apply -k deploy/k8s/overlays/production
```

What the base sets up:

- A Deployment with startup, readiness and liveness probes, a read-only root
  filesystem, all capabilities dropped, and a rolling update that never
  reduces capacity.
- Migrations in an init container, with its own database credentials. The
  role that can alter the schema is never present in the serving container.
- A HorizontalPodAutoscaler between two and six replicas, and a
  PodDisruptionBudget that keeps one serving during a node drain.
- A NetworkPolicy that admits API traffic only from the ingress controller
  and metrics scrapes only from the monitoring namespace.

Configuration is read from the environment. [`.env.example`](.env.example)
lists every variable.

CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) checks
formatting, runs `go vet`, staticcheck and the tests with the race detector,
renders and validates every overlay, and builds the image. Pushes to `main`
publish it to GitHub Container Registry.

## Limits

Things this service deliberately does not do, and what would change that:

- **One tenant.** API keys authenticate a caller but do not scope data. A
  multi-tenant version would add a tenant id to every table and to the
  idempotency key.
- **No holds.** Transfers post immediately. Authorise-then-capture flows need
  pending transfers that reserve funds, which is a second balance per account.
- **The relay polls.** It checks the outbox once a second. `LISTEN/NOTIFY`
  would cut the latency to milliseconds at the cost of a dedicated connection
  per replica.
- **No currency conversion.** A transfer is in one currency. Conversion is two
  transfers through a pair of system accounts, and a rate from somewhere else.
