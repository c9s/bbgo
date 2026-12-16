# 0005 — Execution feed backlog

The decisions about the execution feed (0003) and its persistence (0004) that
were deferred. Each item gives the question, what is known, and the options
discussed. Move an item into 0003 or 0004 once it is decided, and remove it
here.

## Order amendments

The order upsert does not update `price` or `quantity`, so an exchange that
amends an order in place leaves the stored order with its original values.
The upsert only updates a stored order from a copy that has executed at
least as much, which keeps a late copy from taking a filled order back. That
is not a full version check: two copies with the same executed quantity, say
an amended price, are written in arrival order. A full check would compare
with `Order.IsNewerThan` before writing, or add the status rank and
`updated_at` to the SQL condition.

## Orders that close long after they were created

The order backfill starts from the creation time of the last stored order,
less the overlap, and `ClosedOrderBatchQuery` windows by creation time on
most exchanges. An order created before that point that is still open, and
closes while the process is down or while its stream update is lost, is
outside every window, so it is never backfilled. Its trades are, since trades
are windowed by trade time. `bbgo sync` has the same gap, for the same reason.

Moving the checkpoint to `updated_at` does not close it: the window would
start later, not earlier, since the exchanges still filter by creation time.
Options: after the trade backfill, query by ID (`QueryOrder`) the orders that
stored trades name and the orders table lacks; or keep the IDs of the orders
open at shutdown and query them at start.

## Persisting non-terminal orders

Only `Filled` and `Canceled`-with-fill orders are written. Writing every
state (`New`, `PartiallyFilled`, `Canceled` without fill) would let the DB show
live state and could serve restart recovery, at the cost of a much larger
table. Needs the version check above first.

## Rebuilding position and profit stats from the DB

Strategies keep `Position` and `ProfitStats` in persistence (Redis or JSON).
With complete trades in the DB, a restart could rebuild them from trades
instead. Open: which trades belong to which strategy (the order's client
order ID or group ID), what happens to manual adjustments in persistence, and
how far back to replay.

## Periodic full verification

A scheduled diff of the DB against the exchange, like `sync.verify`, would
catch records dropped by a full buffer or a DB outage without waiting for a
restart. Open: the period, which symbols, and whether it writes the missing
records or only reports them.

## Dropping `trades.strategy` and `trades.pnl`

The feed's writer stops writing them (0004), and nothing in the codebase sets
them. Dropping the columns needs a migration, and a check that no external
reader (dashboards, reports) depends on them.

## Other histories

Deposit, withdraw, reward and margin history (loans, repays, interests,
liquidations) still need `bbgo sync`. Moving them into the main process means
a scheduler for REST-only sources, since they have no stream.
