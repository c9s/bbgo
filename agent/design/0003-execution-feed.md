# 0003 — Execution feed

## Context

Trades reach strategies through the user data stream's `OnTradeUpdate`. A
WebSocket can drop a message, and an exchange can fail to send one, most often
around a disconnect. Today each strategy that cares runs its own recovery loop
on `TradeCollector.Recover()` (xmaker, its hedge market, and xdepthmaker), which
means:

- most strategies have no recovery at all;
- N strategies on one session poll the same REST endpoint N times, which eats
  the rate limit;
- missed *order* updates are not recovered by anything, so a trade whose order
  never reached the `OrderStore` waits in the `TradeStore` until it expires, and
  an `ActiveOrderBook` can keep an order that is long gone.

## Decision

Add an `ExecutionFeed` to the exchange session. It merges the user data stream
with REST queries, de-duplicates them, and emits each order state change and
each trade **exactly once per process**. Consumers bind to the feed instead of
`UserDataStream`; the migration is opt-in and starts with
`GeneralOrderExecutor`.

- **Sources.** The stream, for latency. REST, for completeness, triggered by
  three things in order of precision: an order whose executed quantity exceeds
  the trades seen for it (`QueryOrderTrades`, part of order reconciliation); a
  stream reconnect, which backfills from shortly before the disconnect; and a
  periodic `QueryTrades` poll with an overlapping lookback, as the last line of
  defence.
- **Scope.** Symbols registered with `Watch`/`Unwatch` (reference counted) or
  listed in `watchSymbols`, which never expire, plus symbols with open orders or
  recent fills, which are tracked automatically and expire after a TTL. Nothing
  else is polled. The TTL bounds only the REST queries: the stream is merged
  whatever the symbol, and its first order update or trade makes the symbol
  active again.
- **Submitted orders.** `GeneralOrderExecutor` hands every order it submits to
  `TrackSubmittedOrder`, so an order the stream misses entirely (submitted and
  filled during a disconnect) is still reconciled: its symbol becomes active,
  and an order the feed has seen no update for is queried after the grace
  period, then its trades.
- **Trade identity** is `(exchange, symbol, id, side)`, the same as the unique
  key of the `trades` table. `types.TradeKey` gains `Symbol` for this.
- **Order identity** is a version, not an id: see `Order.IsNewerThan` below.
- **Provenance.** `Trade.Source` records where a trade came from (`stream`,
  `rest`, `reconcile`). A recovered trade is processed like any other trade —
  it triggers a hedge — and the flag only informs notification and metrics.
- **Foreign trades** (other processes on the same API key, manual orders,
  liquidations) are emitted. Filtering is the consumer's job, as it is today:
  the trade collector keeps them pending, or, with the order filter disabled on
  futures sessions, applies them to the position on purpose. The feed offers an
  optional filter, a client order id prefix, which is off by default. With it
  set, a trade is held until its order is known, then emitted or dropped; a
  trade whose order never becomes known is dropped after the retention window.
- **Order reconciliation.** Every `reconcileInterval` the open orders of each
  active symbol are read. An open order the stream did not report is emitted;
  an order that left the open orders without a closing update is queried for its
  final state; an order known only from its trades is queried, which recovers
  the order updates of an order that filled at once; and an order whose
  executed quantity exceeds the trades seen for it has its trades queried, once
  per executed quantity. The trades are checked only after a grace period
  following a stream update, because the stream usually sends an order update
  before the trades that filled it; after a REST read they are checked at once.
- **Configuration** lives on the session (`executionFeed:`), disabled by default.
  `GeneralOrderExecutor` binds its order store, active order book and trade
  collector to the feed when the session enables it, and watches its symbol
  for the life of the process.
- **Metrics.** Emitted trades and order updates are counted by exchange and
  source, which measures how lossy each exchange's stream really is.

Persistence and restart semantics are out of scope for this phase; see
Consequences.

## Findings

**A trade can arrive twice with different content.** MAX and Coinbase report a
fill before its fee is settled (`Trade.FeeProcessing`). If the feed emitted only
the first version, the fee would be lost; if it waited for the fee, hedging
would be delayed. The feed emits the fill once, immediately, and emits the
settled fee later through `OnTradeFeeUpdate`. "Exactly once" therefore means
one fill event per trade, with corrections as separate events.

**`isNewerOrderUpdate` is not a de-duplication rule.** The function in
`pkg/bbgo/activeorderbook.go` was written for an order book whose handling is
idempotent, so it may answer "newer" for a duplicate. A feed that re-reads the
same state from REST on every reconcile would re-emit it every time:

- `Filled` vs `Filled` and `Canceled` vs `Canceled` return true;
- a terminal state can be replaced by a non-terminal one, or by another terminal
  one, whenever `UpdateTime` says so;
- `Expired` is not handled;
- equal status and quantity fall back to `UpdateTime`, whose precision differs
  between the stream and REST on some exchanges.

`Order.IsNewerThan` ranks the status (`Triggering < Triggered < New <
PartiallyFilled < terminal`) and is newer only on a higher rank, or an equal rank
with a larger executed quantity. Time is not consulted. Two terminal states may
replace each other only when the executed quantity grows, which covers a stream
`CANCELED` racing a REST `FILLED`. `ActiveOrderBook` keeps the old function until
it is migrated separately.

**`TradeKey` without a symbol collides.** Binance numbers trades per symbol, so
two symbols on one session can produce the same trade id. A per-strategy
collector never noticed, because it only sees one symbol.

**The `TradeStore` fills with foreign trades.** REST returns every fill on the
account, and the collector parks those without a known order in its
`TradeStore`. At the old cap of 1,000 a busy neighbouring bot could evict real
pending trades, so the cap is raised to 5,000.

**The retry and batch trade queries wait for the fee.**
`retry.QueryTradesUntilSuccessful(Lite)` — and `batch.TradeBatchQuery`, which
calls it — treat a trade with `FeeProcessing` as an error and retry until the
fee settles, so one unsettled trade holds back the whole page. The feed calls
`QueryTrades` directly and pages by itself (next page from the last trade's time
and ID, stopping on a page with nothing new), so a recovered trade is emitted at
once and its fee follows through `OnTradeFeeUpdate`.

**The de-duplication memory is bounded by the query window.** Every query
starts within `max(lookback, maxBackfill)` of now, clamped to the feed's start,
so a seen trade is forgotten after that window plus a margin for clock skew: a
REST query can never return a trade the feed has forgotten.

**`TrackSubmittedOrder` must not take the emit lock.** The callbacks run under
`emitMu`, and a strategy may submit an order from one of them (a hedge placed
from a trade callback), so a submit that waited on `emitMu` would deadlock.
It only records the order under `mu` and emits nothing; the submitter already
holds the order.

**An open-orders query races a new order.** An order submitted while the open
orders are being read can be reported by the stream before the query returns
without it. Only an order last updated before the query started is taken for
vanished.

**Order updates that differ only outside the version are dropped.** The feed
compares status and executed quantity, so an amendment that changes the price
or quantity without a fill is not re-emitted. bbgo does not amend orders today.

**`BindStream` asks for more than it uses.** `TradeCollector`, `OrderStore` and
`ActiveOrderBook` take a whole `types.Stream` but only register trade and order
update callbacks. Narrowing them to `TradeUpdateSource` / `OrderUpdateSource`
lets the feed be bound in place of the stream without implementing `Stream`.

## Rejected alternatives

- **De-duplicate in the `TradeStore`.** It is a parking lot for trades waiting
  for their order, with expiry and a size cap, not a seen-set.
- **Keep recovery in each strategy.** It multiplies REST traffic, and every new
  strategy has to remember to add it.
- **Wait for the fee before emitting.** Delays hedging for a value only profit
  accounting needs.
- **Replace `UserDataStream.OnTradeUpdate` transparently.** Changes behaviour for
  every strategy at once; the opt-in path lets each consumer migrate and be
  verified on its own.

## Consequences

- De-duplication is in memory, so the guarantee holds for the life of the
  process. On restart, a lookback replay could apply a trade the restored
  position already contains. The second phase makes the feed persist trades
  (through the trade service, using the table's unique key as the ledger) and
  settles the restart semantics; until then the feed does not replay history
  older than its own start.
- The work lands as a stack of pull requests: `TradeKey` symbol and store size;
  the narrowed bind interfaces; `Order.IsNewerThan`; the trade feed; the
  `GeneralOrderExecutor` binding; order reconciliation; then persistence.
