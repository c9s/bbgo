# 0004 — Execution feed persistence

Status: implemented (`service.ExecutionStore`, `core.ExecutionWriter`,
`ExecutionFeed.EnablePersistence`). Open items live in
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
  The main process holds the MySQL named lock
  `bbgo:<database>:<session>` (`GET_LOCK`, on a connection it
  keeps, since the lock lives as long as its connection); `bbgo sync` checks
  it with `IS_USED_LOCK`. A second main process that cannot take the lock
  warns too. SQLite has no named locks, so neither warns there.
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
- **Orders.** Closed orders that traded: `Status.Closed()` with an executed
  quantity. That is `Filled` and `Canceled` as `BindSync` writes them, and
  also `Expired` with fills (a Binance IOC order that partly filled).
- **What is written is what is emitted.** With `filter.clientOrderIDPrefix`
  set, the orders it excludes, and their trades, are not written either.
- **`Source`.** The `source` column (stream / rest / reconcile) is stored on
  trades. This needs a migration for MySQL and SQLite.
- **Session attributes.** `IsMargin`, `IsFutures`, `IsIsolated` are filled in by
  the feed's writer, the way `BindSync` does it, so REST trades and stream
  trades are stored alike and `SelectLastTrades` finds them.
- **Startup.** The feed reads its checkpoint from the DB: for each symbol it
  polls, the last stored trade and the last stored order. It backfills from
  there less a 10 minute overlap, at most `persistence.maxBackfill` (24h)
  back, up to its own start, and skips the keys already stored (the preload,
  as `SyncTask` does). It reads through `batch.TradeBatchQuery` and
  `batch.ClosedOrderBatchQuery`, the same queries as `bbgo sync`, which cope
  with each exchange's window limits. A backfilled record is **written but
  not emitted**: the feed already clamps emission to its start time (0003),
  so strategies see nothing new, and the DB gets what the previous process
  dropped or never saw. The backfill runs on its own goroutine when the feed
  starts, and every `pollInterval` for the symbols that became active since;
  each symbol is done once, and one that fails is tried again. It waits for
  room in the buffer instead of dropping, since it is not on the trading path.
- **Shutdown.** `bbgo run` closes the feeds after the graceful shutdown (30s,
  in which strategies may still cancel and trade) and after the streams are
  closed, all sessions at once. Each writer flushes for at most
  `persistence.shutdownTimeout` (3m), then aborts the write in flight.
- **Config.** `executionFeed.persistence.enabled` on the session turns the
  writer on; it needs a database, and without one the session logs a warning
  and does not persist. `sync.userDataStream.trades` / `filledOrders` keep
  working. For a session whose feed persists, `BindSync` does not bind its
  stream writers, so a record is never written twice, and
  `sync.userDataStream.futuresPosition` follows the feed's trades instead of
  the stream's.
- **Metrics.** Queue depth, records written, dropped and failed by kind,
  batch write latency, and the lag of the DB behind the feed.
- **Databases.** MySQL first. SQLite is supported in a degraded way: a
  `database is locked` error is counted and the record dropped, like any
  other DB error.
- **Load.** A burst is 200–600 trades. The buffer and batch size are sized
  for that with room to spare (for example buffer 5000, batch 100), and are
  configurable.

## Findings

- **A batch is one transaction, and a failed one is retried record by
  record**, so that one bad record does not lose the 99 good ones around it.
  A record is never retried after that: the next startup backfill is the
  retry.
- **The futures position risk is queried once the trades pause, off the
  trade callback.** The callback only marks the trade's symbol pending and
  never blocks. A goroutine per futures session queries the pending symbols
  in one call once no trade has arrived for
  `futuresPositionQuietPeriod` (3s), and at the latest
  `futuresPositionSyncInterval` (30s) after the first trade of a burst, so
  that a market maker trading every second is still recorded. A failed query
  is retried with a warning, its delay doubling from the quiet period up to
  the interval; trades during the delay join the retry.
  - It replaces a REST call made inside the callback, throttled on the first
    trade of a burst: while the call ran the feed emitted nothing, and the
    stored position was the one at the start of the burst, not after it.
    Its throttle was a map without a lock, shared by every session's
    callback, keyed by symbol alone.
  - It is not a `sessionworker`: that package imports `pkg/bbgo`, where
    `BindSync` lives, and its pool has no way to stop a worker.
  - Only sessions with `futures: true` get a writer. The old filter,
    `trade.IsFutures || trade.IsIsolated`, also matched isolated margin.
  - Nothing is queried on shutdown; the next trade after a restart, or
    `bbgo sync`, records the position.
- **The `source` column is selected by name on MySQL** (`TradeService`
  builds its column list from the `db` tags), so the migration must be
  applied before the new binary queries trades. bbgo applies migrations on
  start.
- **SQLite scans `inserted_at` badly with `SELECT *`** (the stored value has
  no time zone), which has nothing to do with this change; select the
  columns by name in tests.
- **`bbgo run` still runs the startup `SyncTask`** unless `--no-sync` is
  given. With persistence on it does nothing the backfill does not, so
  `--no-sync` shortens the startup.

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
- **A MySQL named lock belongs to the server, not to a database.** Two
  deployments on different databases of one server, both with a session named
  `binance`, would share a lock named after the session alone and warn about
  each other. The name is `bbgo:<database>:<session>`, with `DATABASE()` read
  on the lock's own connection. A name over MySQL's 64 characters, which
  `GET_LOCK` rejects, is replaced by a hash of the two.
- **The lock lives and dies with its connection.** A pod that is killed or
  crashes releases it, so it never leaves a stale "someone is writing". The
  other side: the connection idles, and a server that closes it after
  `wait_timeout` (8 hours by default) releases the lock silently, after which
  nothing warns. Accepted, since the lock only warns.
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
