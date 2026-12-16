# 0004 — Execution feed persistence

Status: decided, not implemented. Open items live in
[0005 — execution feed backlog](0005-execution-feed-backlog.md).

## Context

Trades and orders reach the database in two ways today:

- **`bbgo sync`, run by cron** next to the main process. It runs `SyncTask`
  (`pkg/service/sync_task.go`): it loads the last records from the DB as an ID
  set, resumes from the time of the last one, and upserts whatever REST
  returns. `bbgo run` does the same on startup unless `--no-sync` is given.
- **`sync.userDataStream.trades` / `filledOrders`**, bound by
  `Environment.BindSync` to `UserDataStream.OnTradeUpdate` /
  `OnOrderUpdate`. It writes in the callback, synchronously, and recovers
  nothing: a trade the stream drops is in the DB only after the next cron run.

The goal is to drop the cron job. The main process should be the only writer,
and should write trades and orders as they happen. The `ExecutionFeed` (0003)
already merges the stream with REST and emits each trade and each order update
once, so the feed is the natural source for the writer.

## Decision

Scope is **trades and orders**, plus the futures position risk
(`QueryPositionsAndInsert`), which is driven by trades. Deposit, withdraw,
reward and margin history stay with `bbgo sync`.

- **One writer per account.** There is one process per account and DB. The
  main process writes. `bbgo sync` stays as a command, for history backfill
  and first-time setup, and warns when it finds the main process writing.
- **Symbols.** The feed writes what it polls: active symbols, `Watch`ed
  symbols and `watchSymbols`. A session with no strategy can still run a feed
  with persistence, with its symbols in `watchSymbols`, to record an account.
- **Asynchronous, batched writes.** The feed hands records to a bounded
  channel. A writer goroutine drains it and writes in batches. The feed never
  waits for the DB, so the DB cannot slow down a hedge.
- **Best effort.** A full buffer drops the record and counts the drop. A DB
  error is logged and counted; it never pauses trading. The next startup
  backfill (below) recovers what was dropped.
- **Trades.** Written as they are emitted, fee-processing trades included
  (with `fee=0`). `OnTradeFeeUpdate` writes the trade again with the fee. The
  feed's writer does not write `strategy` or `pnl`: nothing in the codebase
  sets them, and profit per strategy belongs in the `profits` table.
- **Orders.** Terminal orders only, as today: `Filled`, or `Canceled` with an
  executed quantity.
- **`Source`.** The `source` column (stream / rest / reconcile) is stored on
  trades. This needs a migration for MySQL and SQLite.
- **Session attributes.** `IsMargin`, `IsFutures`, `IsIsolated` are filled in by
  the feed's writer, the way `BindSync` does it, so REST trades and stream
  trades are stored alike and `SelectLastTrades` finds them.
- **Startup.** The feed reads its checkpoint from the DB: for each symbol it
  polls, the last stored trade. It backfills from there (capped by
  `MaxBackfill`) and preloads the stored IDs into its seen-set, as `SyncTask`
  does. A backfilled trade older than the feed's start is **written but not
  emitted**: the feed already clamps emission to its start time (0003), so
  strategies see nothing new, and the DB gets what the previous process
  dropped or never saw.
- **Shutdown.** The writer flushes the buffer on shutdown, for at most three
  minutes, then gives up and logs what it dropped.
- **Config.** `executionFeed.persistence` on the session turns the writer on.
  `sync.userDataStream.trades` / `filledOrders` keep working. For a session
  whose feed persists, `BindSync` does not bind its stream writers, so a
  record is never written twice.
- **Metrics.** Queue depth, records written, dropped and failed by kind,
  batch write latency, and the lag of the DB behind the feed.
- **Databases.** MySQL first. SQLite is supported in a degraded way: a
  `database is locked` error is counted and the record dropped, like any
  other DB error.
- **Load.** A burst is 200–600 trades. The buffer and batch size are sized
  for that with room to spare (for example buffer 5000, batch 100), and are
  configurable.

## Findings

- **The trades unique key already includes the symbol.** `trades` has
  `UNIQUE KEY (exchange, symbol, side, id)`, which matches the new
  `TradeKey`, so Binance's per-symbol trade IDs do not collide in the DB.
  `orders` is `UNIQUE (order_id, exchange)`.
- **The trade upsert rewrites the whole row**, `strategy` and `pnl` included.
  That would let a NULL from the feed overwrite a value written by someone
  else. Nobody sets those fields today, so not writing them is enough; the
  column drop is in the backlog.
- **The order upsert updates only `status`, `executed_quantity`, `is_working`
  and `updated_at`, and only from a copy that has executed at least as
  much.** Writing terminal orders only would make a late copy harmless, but
  the store does not know who calls it, so it guards itself: a late
  `PartiallyFilled` copy cannot take a `Filled` row back. On MySQL the
  quantity is compared at the column's scale (`ROUND(..., 8)`), or a dnum
  quantity with more decimals than the column reads as having executed less
  than its own stored copy. It is not a full version check (backlog).
- **A copy of a trade without a fee does not reset a stored fee.** The fee is
  overwritten only by a non-zero fee, or when the stored fee is zero. On MySQL
  `fee_currency` is assigned before `fee`, because `ON DUPLICATE KEY UPDATE`
  assigns from left to right and a column read after its assignment reads the
  new value.
- **The MySQL `orders.uuid` and `trades.order_uuid` are binary.** They are
  written with `UUID_TO_BIN(:uuid, true)` and read with `BIN_TO_UUID`, as
  `OrderService` and `TradeService` do; a uuid written as text reads back
  wrong.
- **Writing before emitting is not needed with async writes.** The emit path
  does not wait for the DB, so there is no ordering between the two.
- **`SyncTask` uses the DB as its checkpoint.** It needs no cursor of its own,
  and neither does the feed: the last stored trade per symbol is the
  checkpoint.

## Rejected alternatives

- **Synchronous writes in the emit path.** A slow DB would delay every trade
  callback, hedges included.
- **Blocking, or spilling to disk or Redis, when the buffer is full.** Blocking
  ties trading to the DB; a spill file is a second store to recover. The
  startup backfill already recovers dropped records from the exchange.
- **Starting the feed only after the startup `SyncTask` finishes.** It works,
  but startup gets slower, the gap between the two has to be covered by the
  feed's lookback anyway, and the two paths would write with different rules.
- **Persisting every order state.** The orders table would grow by every
  `New` and `Canceled`-without-fill order, and the upsert has no version
  check. Deferred, see the backlog.

## Consequences

- Once the feed persists, the cron `bbgo sync` for trades and orders can be
  removed. It is still needed for the other histories.
- A dropped record reaches the DB at the next restart, not sooner. The
  periodic verify in the backlog would close this gap without a restart.
- Symbols the feed does not poll are not written. A trade on such a symbol
  made from the exchange UI reaches the DB only if the stream delivers it, or
  through `bbgo sync`.
