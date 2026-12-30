# Market data layer

`pkg/marketdata` reads historical market data from several origins and merges it
into a single stream ordered by event time. The backtest engine reads its klines
through it; see [Wiring it into the engine](#wiring-it-into-the-engine).

## Why it exists

The engine could previously consume one thing from one place. `service.BackTestable`
exposes a single streaming method returning `chan types.KLine`,
`backtest.Exchange.SubscribeMarketData` dropped every channel that is not
`KLineChannel`, and the multi-source path in `pkg/cmd/backtest.go` pulled one
kline from each session in turn **without comparing timestamps at all**. So two
exchanges with different kline density silently desynchronised, and L2 had no
way in.

## The three pieces

**`marketdata.Event`** is a tagged union over klines, trades, book snapshots and
updates, book tickers, mark prices, metrics and Binance's bookDepth bands. Each
carries an `OrderKey` that totally orders it against every other event:
nanosecond event time, then a class rank, then the venue sequence, then a source
index.

The rank encodes causality. At one timestamp a trade precedes the book update it
caused; a snapshot precedes the updates applied on top of it; klines come last,
because a kline closing at T summarizes everything up to T. Within klines a
shorter interval precedes a longer one, which reproduces the deliberate
`ORDER BY end_time ASC, start_time DESC` in `BacktestService.QueryKLinesCh` — the
matching engine has to see the 1m bar before the 1h bar that closed at the same
instant.

**`marketdata.Source` and `Cursor`** are a pull-based iterator. A source declares
a `Capability`, and `Open` rejects a request it can serve nothing of rather than
returning an empty cursor. Errors live in exactly one place, `Err()`, which is
what the old `chan types.KLine` plus `chan error` pair kept getting wrong.

**`marketdata.Merge`** is a `container/heap` k-way merge: `O(n log k)` comparisons
and `O(k)` resident memory, with no global buffer and no global sort. That is what
makes a multi-year, multi-source tick replay possible; the previous CSV path read
every tick into memory and sorted it.

## Providers

| type | package | serves | notes |
|---|---|---|---|
| `binanceCsv` | `sources/binancecsv` | trades, aggTrades, klines, bookTicker, bookDepth, metrics | data.binance.vision archives. **No L2.** |
| `replay` | `sources/replay` | whatever was recorded, including L2 | records a live stream and plays it back |
| `amberdata` | `sources/amberdata` | trades, L2 snapshots and events, OHLCV, tickers, funding rates, liquidations, open interest, long/short ratio | needs a paid key; `cloudsync` reads the Parquet bulk files |
| `grpc` | `sources/grpcsource` | whatever the server serves | client only; no server implementation yet |
| — | `sources/backtestdb` | klines | the `service.BackTestable` store `bbgo backtest --sync` fills; built in code per exchange, not from config |

### There is no L2 in the public Binance archives

This trips people up, so it is worth stating plainly. data.binance.vision
publishes no depth-diff dataset and no price-level snapshot dataset. The two
datasets whose names suggest otherwise do not help:

- `bookTicker` is L1 only — one best bid and one best ask — and it was
  discontinued: the last file is 2024-03-30, coverage starting 2023-05-16.
- `bookDepth` is aggregate notional within ±1–5% bands of mid, sampled about
  once a minute. It has no prices.

So `binancecsv` does not declare `BookChannel` and says why when asked for it.
Real L2 comes from AmberData, from a recording, or from a gRPC server.

### Timestamp precision is not fixed

Binance moved its **spot** archives from milliseconds to **microseconds**
somewhere between 2023-11 and 2025-01, without renaming the column and without
announcing a date. Futures stayed on milliseconds. `archive.ParseEpochNano`
therefore classifies each value by magnitude, which is exact because the units are
three orders of magnitude apart. A date-keyed table was rejected: the cutover is
undocumented, differs per dataset, and Binance regenerates historical files.

Futures archives also carry a header row while spot archives do not, so
`archive.Reader` detects one by testing whether the first field is numeric.

### Order book sequences are not counters

`marketdata.SequenceContiguous` compares `Event.PrevSeq` — the predecessor the
venue names — and not `Seq + 1`. Binance's `u` is the id of the *last individual
update* inside a batched event, so consecutive events jump by however many updates
they carried: a real capture goes from 100529710516 to 100529710641 with nothing
missing. The rule that actually holds is `U == previous u + 1`.

Where a source cannot supply `PrevSeq`, `BookState` counts the updates it could
not verify rather than accepting them silently or rejecting them falsely. Today
that is the case for:

- **recordings**, because Binance's `pu` lives on `depth.Update` and
  `types.Stream` emits only the inner `SliceOrderBook`;
- **the AmberData REST feed**, which has no equivalent field.

The AmberData **Parquet** files do carry it as `metadata.firstUpdateId`, so that
path proves contiguity.

## Trying it out

```bash
# warm the archive cache
bbgo marketdata download --market um --dataset aggTrades,klines \
    --interval 1h --symbol BTCUSDT --since 2026-09-15 --until 2026-09-17

# print the merged stream; it asserts ordering as it goes
bbgo marketdata dump --market um --dataset aggTrades,klines --interval 1h \
    --symbol BTCUSDT --since 2026-09-15T23:59:00Z --until 2026-09-16T00:01:00Z

# capture real L2, then replay it and verify the book
bbgo marketdata record --session binance --symbol BTCUSDT \
    --channels book,trade --depth full --out ./rec --duration 5m
bbgo marketdata dump --replay ./rec --symbol BTCUSDT --check-book

# or drive everything from a config file
bbgo marketdata dump --config config/marketdata.yaml --from-config \
    --since 2026-09-15 --until 2026-09-16 --check-book
```

### The only source of liquidations

No public archive publishes liquidations, so `amberdata`'s `liquidations` endpoint
is the layer's only producer of `EventTypeLiquidation`. `types.LiquidationInfo`
has no field for the venue's `positionType` or `unit` — and `unit` matters,
because some venues report volume in contracts rather than base asset — so the
raw record is carried on `Event.Raw` alongside it.

## Adding a provider

1. Create `pkg/marketdata/sources/<name>/`, implement `marketdata.Source`, and
   honour the `Cursor` contract in its doc comment — particularly that events are
   non-decreasing and that `Close` releases everything.
2. Declare a `Capability` that is honest about what the origin has. Rejecting a
   request beats returning nothing.
3. Adapt a push-style feed with `marketdata.NewChanCursor`, which implements
   backpressure once for everyone.
4. Register it in `pkg/marketdata/registry` and add its type constant to
   `pkg/marketdata/config.go`.
5. If it is a REST API, follow `doc/development/exchange-api-layer-guide.md`:
   one `//go:generate requestgen` request struct per endpoint, with the generated
   `*_requestgen.go` committed. `amberdata` shows the pattern for an API that
   wraps everything in an envelope and needs its own error classification — the
   `RestClient` overrides `SendRequest` so every generated `Do` inherits it.
6. Test against real data from the venue, not fixtures written to match the
   decoder. Every provider here does: `binancecsv` uses trimmed real archives,
   `replay` a real capture, `amberdata` the vendor's own published response
   examples plus a real Parquet sample.

## Wiring it into the engine

The backtest engine reads its klines through this layer.

- `backtest.Exchange.KLineRequest` turns a session's subscriptions into a
  `marketdata.Request`: the cross product of its symbols and kline intervals,
  plus the interval the matching engine needs and the report intervals. That is
  the same set of klines the engine always loaded.
- Each session's source is `Exchange.MarketDataSource()`. By default it is
  `sources/backtestdb` over the `service.BackTestable` the exchange was created
  with, so `bbgo backtest` over a synced database reads exactly what it read
  before; `SetMarketDataSource` replaces it.
- `backtest.RunExchangeSources` opens every session's source, merges them in one
  `MergeCursor` named by session, and hands each kline to its own exchange's
  `ConsumeKLine`. This replaced the loop in `pkg/cmd/backtest.go` that pulled one
  kline from each session in turn without comparing timestamps, and stopped when
  the first session ran out.
- A source error stops the replay and fails `bbgo backtest`: the merge fails
  fast, and the command returns the error instead of writing a report from
  truncated data.
- When the config declares `backtest.dataSources`, `bbgo backtest` reads them
  instead of the database and needs none. The sources are built by
  `pkg/marketdata/registry`, and `backtest.SourceBackTestable` gives each
  session the sources whose capability covers its exchange and its market
  (merging them when several do). It also answers the kline queries outside
  the replay — the matching engine's first price and the strategies' kline
  history — by reading a window of the source, so across a gap in the data it
  returns fewer klines than the database, which would reach past the gap.
- Nothing else of the config's environment is set up on that path, as on the
  database path. In particular not `persistence`: a strategy syncing its
  simulated state into the live bot's Redis or JSON store, under the same
  instance ID, would replace the live state.
- A session reads only the sources of its own market: `Capability.Market` is
  `spot` or `futures`, and a `futures: true` session with only spot data (or
  the other way round) fails instead of simulating futures on spot prices. A
  source that does not report a market is taken for either.
- Each kline subscription must come from one source. Two sources serving the
  same symbol and interval would replay two price series as one, so the merge
  refuses them; restrict the sources' `symbols` or `intervals`.
- Only the subscribed klines reach the matching engine. An archive source
  configured with more `intervals` than the run uses reads only the requested
  ones (the configured list restricts, it never adds), and the feed drops
  anything else a source serves.
- `premiumIndexKlines` are served on their own channel, never as klines: their
  values are a basis near zero, not prices.
- The history queries skip archives the publisher does not have (a symbol
  listed after the start of the lookback has a shorter history, as in a
  database) and never read past the end of the backtest. The replay itself
  still fails on a missing day.
- Without `endTime` the backtest ends with the last completed UTC day, the last
  one the archives are published for. Without `backtest.sessions` it uses the
  exchanges the sources serve.
- `--sync` downloads the archives into the cache ahead of the run, for the
  intervals each source serves, so parallel optimizer workers start from a warm
  cache. Each download writes its own temporary file, so workers that fetch the
  same archive at once do not corrupt it.
- `--csv` reads `backtest.dataSources` too. Without them it translates the
  deprecated `backtest.csvConfig` into a `binanceCsv` source over the klines of
  the same market: the local CSV files that path used to read were written by a
  downloader that no longer exists, and `BacktestServiceCSV` is no longer used.

To backtest from the Binance archives with no database:

```yaml
backtest:
  startTime: "2022-05-09"
  endTime: "2022-05-16"
  symbols: [BTCUSDT]
  sessions: [binance]
  dataSources:
    - type: binanceCsv
      params:
        market: spot
        datasets: [klines]
        symbols: [BTCUSDT]
```

Only klines drive the matching engine, so the sources have to serve every kline
interval the run needs — the subscribed ones, 1m (or 1s) for the matching
engine, and 1h and 1d for the report. A session whose sources leave one out is
rejected before the replay starts, rather than replaying it as nothing, and a
trades-only source is rejected the same way. A missing archive day fails the
run unless `allowMissingDays` is set.

Over the same database the result is unchanged: `TestRunExchangeSources_SameResultAsLegacyLoop`
replays a deterministic strategy through the old loop and through the merge and
requires identical trades and balances.

Still to do: `KLineRequest` drops `BookChannel` and `MarketTradeChannel`
subscriptions with a log line, because the matching engine only consumes klines.
Replaying them means `ConsumeKLine` becoming `ConsumeEvent`, with
`e.currentTime` advancing from `ev.Key.TimeNs` for every event type rather than
only for klines, which is what makes intra-bar order timing meaningful. A
strategy wanting klines from a trades-only source would get them from
`pkg/core/klinedriver.TickKLineDriver`, whose `ProcessTick` takes an explicit
time for exactly this reason.
