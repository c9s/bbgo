# Fubon futures exchange

The `fubon` exchange reads Taiwan index futures market data. A local [sidecar](../../pkg/exchange/fubon/sidecar/README.md) supplies the market data token through a Unix socket; the Go adapter queries the broker's plain HTTP API for products, candles, and quotes. The sidecar uses the broker's Python SDK. No order or account calls are supported.

Set up and start the sidecar as its README describes, then set `FUBON_SIDECAR_SOCKET` to the same socket path for bbgo. A session that is not `publicOnly` can use another variable, `<PREFIX>_SIDECAR_SOCKET`, through `envVarPrefix`. Public sessions and the backtest sync read only `FUBON_SIDECAR_SOCKET`. A minimal sync and backtest configuration is:

```yaml
sessions:
  fubon:
    exchange: fubon
    futures: true
    publicOnly: true

backtest:
  startTime: "2026-01-01"
  endTime: "2026-02-01"
  sessions: [fubon]
  symbols: [MXFTWD]
  accounts:
    fubon:
      balances:
        TWD: 1000000
```

Run `bbgo backtest --sync --config bbgo.yaml` to fetch candles and backtest. Re-syncing with `--sync` queries every closed period again, because gaps between trading sessions look like missing candles; allow roughly 8 minutes for one symbol-year.

`TXFTWD`, `MXFTWD`, and `TMFTWD` are continuous near-month futures. Their multipliers come from the product list (currently 200, 50, and 10). Candle and ticker volume is lots times the multiplier; quote volume is zero because the API provides no turnover. `StepSize` is 1 in these converted units, so a backtest accepts a quantity of 75 for MXF even though it is not a whole number of lots. The series jumps at each contract rollover; a backtest books that jump as profit or loss.

Candle requests use **trading dates**. A Friday night bar can have Monday's trading date, and holidays can push it further ahead. Candles appear only after that trading date has closed, so today's bars are not yet available. Regular 30-minute and hourly bars begin at 08:45; `types.Interval.Truncate` does not give their start. There are no daily bars because the API reports regular and after-hours sessions separately.

Markets are cached for 24 hours by bbgo. A backtest needs the sidecar at least once a day to refresh the product list, even if candles are already cached. This adapter does not support orders, balances, account queries, or streams.
