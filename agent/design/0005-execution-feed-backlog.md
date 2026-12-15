# 0005 — Execution feed backlog

The decisions about the execution feed (0003) and its persistence (0004) that
were deferred. Each item gives the question, what is known, and the options
discussed. Move an item into 0003 or 0004 once it is decided, and remove it
here.

## Order amendments

The order upsert does not update `price` or `quantity`, so an exchange that
amends an order in place leaves the stored order with its original values.
Related: the upsert has no version check, so if non-terminal orders are ever
written, an older update written late overwrites a newer one. A fix would
compare with `Order.IsNewerThan` before writing, or make the SQL conditional
on the status rank and the executed quantity.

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
