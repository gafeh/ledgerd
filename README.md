# Ledgerd

A double-entry ledger service written in Go. Accounts, immutable postings, exact decimal
arithmetic, idempotent transfers, and a reconciliation endpoint that proves the books balance.

**Live demo:** https://ledgerd.vercel.app

Most systems that move money started life as a `balance` column and an `UPDATE` statement. That
works until the day it doesn't, and by then nobody can reconstruct what happened. This service
takes the opposite approach. A balance is never a fact you write down. It's a consequence of
entries you can't take back.

The interesting work here isn't the HTTP layer. It's the set of invariants that hold even when the
application is wrong, and the reconciliation job that can prove they held.

---

## What it guarantees

These five statements are true for anyone holding the application's own database credentials and a
`psql` prompt. The application can be buggy and they still hold.

**1. Every transaction balances.** The postings of a transaction sum to zero in every currency it
touches. A deferred constraint trigger checks this at `COMMIT`, so legs can be inserted one at a
time, but an unbalanced transaction can never commit.

**2. History is immutable.** `UPDATE` and `DELETE` on `postings` and `transactions` raise an
exception. The application role isn't granted either privilege, and a trigger refuses both even for
the table owner. There's no soft-delete flag and no edit path. A mistake is corrected by posting a
reversing entry, the way a ledger has always worked.

**3. No balance can be written by hand.** `accounts.balance_minor` has exactly one writer, a
`SECURITY DEFINER` trigger that fires when a posting is inserted. The application role holds
column-level `INSERT` on `accounts` that excludes the balance column, so it can't even seed an
opening balance at account creation. Money enters the system by being posted or not at all.

**4. A posting can't land in the wrong currency.** A composite foreign key on
`(account_id, currency)` makes it a referential error. No trigger, no application check, no way
around it.

**5. A retried request posts once.** The idempotency key is claimed before anything else is
written, so a concurrent duplicate blocks on that row until the first writer commits and then
replays instead of double-posting. Sixteen simultaneous identical requests produce one transaction.

`GET /v1/reconciliation` recomputes every balance from the postings and reports any disagreement.
The test suite corrupts a balance by one cent through a privileged connection and asserts the
report catches it, which means the endpoint is known to be capable of failing. A check that can
only ever say "fine" isn't a check.

---

## Money

Amounts are an `int64` count of the currency's minor unit, paired with the currency that fixes the
scale. There's no floating point anywhere in the module, and no decimal library either. Addition is
integer addition with an overflow guard.

```
USD 2 decimals    EUR 2    GBP 2    NGN 2    KES 2    ZAR 2    JPY 0    KWD 3    BTC 8
```

Parsing is strict. `1.005` in USD is an error, not a rounding opportunity, because the moment you
allow a third decimal place you've allowed the system to invent or destroy a fraction of a cent.
`1200.00` in JPY parses fine, since the extra digits are zeros and drop away cleanly. A JPY balance
renders as `1750000` with no decimal point, which is the detail that tells you the scale handling
is real.

Postings are signed. A positive amount is a debit, a negative amount is a credit, and value flows
from the credited account to the debited one. One signed column beats a separate amount and a
direction flag, because the balance rule becomes a sum and the database can check it.

---

## Try it

The demo books hold ten accounts in two currencies, eleven transactions and twenty-six postings.
The payments are three-leg transactions where the sender is credited for the total, the recipient
takes the net, and the fee lands in a revenue account.

The console has a panel of proofs. Each one fires a deliberately broken request at the live API and
shows the status code and response body that came back. Nothing in it is mocked.

| Proof | Result |
| --- | --- |
| A transaction that doesn't balance | 422 with the residual per currency |
| An amount too precise for its currency | 400 |
| Currencies netted against each other | 422 |
| An overdrawn account | 409 |
| A misspelled field name | 400 |
| The same idempotency key twice | 201, then 200 with the original transaction |

Post a payment yourself with a fee, then hit "post twice with one key" and watch the balance move
once.

---

## The API

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/healthz` | Liveness |
| GET | `/readyz` | Pings the database |
| GET | `/v1/currencies` | Supported codes and their scales |
| POST | `/v1/accounts` | Create an account. The balance always starts at zero |
| GET | `/v1/accounts` | Every account with its balance |
| GET | `/v1/accounts/{id}` | One account with its balance |
| GET | `/v1/accounts/{id}/entries` | Statement with a running balance computed in SQL |
| POST | `/v1/transfers` | Two-leg transfer |
| POST | `/v1/transactions` | Any number of legs, must balance per currency |
| GET | `/v1/transactions` | Recent journal |
| GET | `/v1/transactions/{id}` | One transaction with its postings |
| GET | `/v1/reconciliation` | Full report, always 200 |
| GET | `/v1/reconciliation/status` | 204 when balanced, 503 when not |
| GET | `/v1/trial-balance` | Totals by currency and account class |

A transfer:

```bash
curl -X POST https://ledgerd.vercel.app/v1/transfers \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: demo-0001' \
  -d '{
    "from_account_id": "...",
    "to_account_id": "...",
    "amount": { "amount": "125.50", "currency": "USD" },
    "reference": "inv-118",
    "narration": "invoice 118"
  }'
```

Send `Idempotency-Key` on either write endpoint. A first write returns 201. A replay returns 200
with `Idempotency-Replayed: true` and the original transaction. The same key with a different body
returns 409, because silently accepting it would hide a client bug.

Errors are RFC 9457 problem details. An unbalanced request tells you exactly how far off it is:

```json
{
  "type": "https://github.com/gafeh/ledgerd/docs/errors#unbalanced-transaction",
  "title": "Transaction does not balance",
  "status": 422,
  "detail": "ledger: postings do not balance, residual 0.01 USD",
  "residual": { "USD": "0.01" }
}
```

JSON decoding rejects unknown fields. Send `ammount` instead of `amount` and you get a 400, because
quietly ignoring it is how money goes missing.

The statement endpoint derives its running balance with a window function over the postings, so it
arrives at the same number as the cached balance column by a completely different route. When those
two disagree, something is wrong and you want to know.

---

## Running it locally

You need Go 1.23 or newer, Docker, and a shell. The examples use PowerShell.

```powershell
docker compose up -d

$env:LEDGER_DSN = "postgres://ledger:ledger@127.0.0.1:5433/ledger?sslmode=disable"
go run ./cmd/migrate

$env:LEDGER_APP_DSN = "postgres://ledger_app:ledger_app@127.0.0.1:5433/ledger?sslmode=disable"
go run ./cmd/seed
go run ./cmd/ledgerd
```

The console is at http://localhost:8080.

Two roles, on purpose. `ledger` owns the schema and runs migrations. `ledger_app` is what the
service connects as, and it can read everything, insert accounts, transactions and postings, and
nothing else. If you want to see guarantee three fail to fail, connect as `ledger_app` and try to
set a balance.

---

## Tests

The store and API tests need a real database, since most of what they check lives in the schema.
Give them one of their own so they don't write into your demo data.

```powershell
docker exec -it ledgerd-db-1 psql -U ledger -d postgres -c "CREATE DATABASE ledger_test OWNER ledger;"

$env:LEDGER_DSN = "postgres://ledger:ledger@127.0.0.1:5433/ledger_test?sslmode=disable"
go run ./cmd/migrate

$env:LEDGER_TEST_DSN = "postgres://ledger_app:ledger_app@127.0.0.1:5433/ledger_test?sslmode=disable"
$env:LEDGER_TEST_OWNER_DSN = "postgres://ledger:ledger@127.0.0.1:5433/ledger_test?sslmode=disable"

go test ./... -count=1
```

The money and domain tests run with no database at all.

| Test | What it proves |
| --- | --- |
| `TestNoRoundingDrift` | Ten additions of 0.10 make exactly 1.00 |
| `TestParseRejects` | Over-precise input errors instead of rounding |
| `TestValidateRejectsPerCurrencyImbalance` | Legs that net to zero only by ignoring currency are refused |
| `TestUnbalancedInsertCannotCommit` | Hand-written SQL is rejected at `COMMIT`, not by Go |
| `TestHistoryIsImmutable` | Five tamper attempts fail and the balance is unchanged after |
| `TestConcurrentTransfersAreExact` | Two hundred racing transfers land on exactly 200.00 |
| `TestConcurrentReplayOfOneKey` | Sixteen duplicate requests produce one transaction |
| `TestReconcileDetectsBalanceDrift` | A one-cent corruption is caught and named |
| `TestReconcileUnderConcurrentWrites` | Five reports during live traffic, no false positives |

That last one matters more than it looks. Reconciliation runs inside a `REPEATABLE READ` read-only
transaction, so all of its queries see one snapshot. Without that, transfers landing between the
queries make a healthy ledger look broken, and a reconciliation job that cries wolf gets ignored
within a week.

---

## Reconciliation as a job

```
LEDGER_APP_DSN=... go run ./cmd/reconcile
LEDGER_APP_DSN=... go run ./cmd/reconcile --json
```

It exits 1 when the books don't balance, so it drops straight into cron or a CI gate. Against the
seeded books on a managed Postgres in `us-east-2`, a full run takes 50 to 250 milliseconds.

---

## How it's deployed

One container image, built from the root `Dockerfile` and run on Vercel's container runtime, with
Neon for Postgres. The same image runs locally with `docker run`, so there's nothing in the
deployment that you can't reproduce on your laptop.

Migrations are a deliberate manual step. Running them automatically on boot is a footgun the moment
two instances start at once, and this isn't large enough to justify a migration leader election.

Expect a second or two on the first request after a quiet period. The container suspends when idle
and has to start and connect again. That's the price of not paying for an always-on process, and
for a demo it's the right trade.

---

## Decisions worth explaining

**Minor units instead of `NUMERIC`.** Postgres `NUMERIC` is exact, but Go has no native decimal, so
every read and write would pass through a third-party big-number wrapper and a string conversion.
Integer minor units with a per-currency scale give exact arithmetic in both places, cheap sums in
SQL, and overflow you can actually detect.

**Signed postings instead of debit and credit columns.** The balance rule becomes `sum = 0`, which
a database can check. With two columns and a direction flag, it becomes application logic, and
application logic isn't what you want standing between a bug and the general ledger.

**No ORM.** The schema is the product here. Triggers, deferred constraints, composite foreign keys
and column-level grants are the parts worth showing, and an ORM's job is to hide exactly those.
`pgx` is the only third-party dependency in the entire module.

**The invariants live in the database.** Every check could have been written in Go. Then every
future script, migration, backfill and support query would be free to violate it. A constraint is
only a constraint if it's in the one place everything has to go through.

---

## Limitations

**`allow_negative` is a blunt instrument.** It means "this account may carry a credit balance",
which is the normal state for liability, equity and revenue accounts. Real overdraft policy belongs
in an authorization layer above the ledger, with limits per account and per product. The flag keeps
the rule in one place, which is right at this size and wrong at any real scale.

**Reconciliation is O(n).** It reads every posting. That's comfortable into the low millions of
rows on Postgres and then it isn't. The fix is a per-account checkpoint holding a balance as of a
known posting id, so each run only reconciles what's arrived since. The endpoint keeps its shape and
the job stops growing with history.

**Transfers serialize per account.** The balance trigger takes a row lock, so concurrent transfers
touching the same account queue up. That's exactly what makes the concurrency test come out exact
without serializable retries, and it also means a hot account becomes a bottleneck. The usual answer
is to shard a hot account into sub-accounts that reconcile together.

**There's no authentication.** This is a demonstration with seeded data and no real money. Anything
production needs authentication, authorization scoped per account, rate limiting, and an audit trail
of who posted what.

**Privilege separation is enforced locally, not in the hosted demo.** The two-role setup is real in
the Docker environment and the tests run against the restricted role. The hosted instance connects
as the database owner, because setting up a second role on the managed provider wasn't worth the
friction for a demo. The triggers still hold there. The grants don't.

**No FX.** Multi-currency means each currency balances independently. There's no exchange-rate
handling, and converting between currencies would need a dedicated FX account pair so the gain or
loss has somewhere to land.

---

## Layout

```
cmd/ledgerd      HTTP server
cmd/migrate      applies db/migrations in order, tracked in schema_migrations
cmd/seed         writes the demo books
cmd/reconcile    reconciliation as a CLI, exits non-zero when the books don't balance
internal/money   exact fixed-point amounts, no float, no dependencies
internal/ledger  accounts, postings, the balance invariant, no I/O
internal/store   Postgres persistence and error translation
internal/api     routing, problem details, strict decoding
web              embedded single-page console
db/migrations    schema, triggers, roles
```

The dependency direction only points inward. `money` knows nothing about `ledger`, `ledger` knows
nothing about `store`, and `store` knows nothing about HTTP. You can read the whole domain without
knowing it's ever stored or served.

---

## License

MIT
