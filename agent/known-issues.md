# Known issues

Defects that are known and not fixed yet. Read the section of an adapter before
changing it, and check here before reporting something as new.

## How to use this file

- **Fixing one:** reproduce it with an offline test first, open one pull request
  per topic, and **delete the entry in that same pull request**. IDs are never
  reused, so gaps in the numbering are normal.
- **Adding one:** take the next free number of the section, name the function
  (line numbers go stale), and say how you know.
- **Order changes:** an entry that changes what is sent to a venue needs a test
  that asserts the request.

| evidence | meaning |
|---|---|
| repro | reproduced offline with a test or a recorded message |
| code | established by reading the code |
| venue | also depends on venue behavior that was **not** verified; check the venue documentation before fixing |

The first version comes from a review of `pkg/exchange` in December 2026. The
entries under "Funds and orders" and most of the "code" entries that name a
wrong argument were checked again against `main` when this file was written; the
rest were not all rechecked. Confirm an entry still holds before acting on it.

## In review

Fixed in open pull requests. Remove a row when its pull request is merged, and
move it back to a section below if the pull request is closed.

| PR | issue |
|---|---|
| [#2935](https://github.com/c9s/bbgo/pull/2935) | Binance never returns its `fastjson` parser to the pool, and never parses `continuous_kline` |
| [#2938](https://github.com/c9s/bbgo/pull/2938) | Binance `Withdraw` sends the address tag as the network |
| [#2939](https://github.com/c9s/bbgo/pull/2939) | Binance logs the ed25519 private key when it fails to parse |
| [#2940](https://github.com/c9s/bbgo/pull/2940) | MAX `Withdraw` ignores the network |
| [#2941](https://github.com/c9s/bbgo/pull/2941) | Bitfinex stop orders send the stop and limit prices in the wrong fields. Not tried with a live order |

## Funds and orders

Fix these first: they can move the wrong amount, place a wrong order, or hide a
failed cancel. They are listed once here, not again in the adapter sections.

| ID | where | issue | fix | evidence |
|---|---|---|---|---|
| F-1 | binance `Withdraw` | the amount is formatted with `%f`, so it is rounded to 6 decimals: 0.12345678 is sent as 0.123457, more than requested | `amount.String()` | code |
| F-2 | binance `cancelFuturesAlgoOrder` | with `OrderID == 0` it cancels **every** algo order of the symbol, even when `ClientOrderID` is set; the regular futures cancel ignores `ClientOrderID` too | cancel by client ID, return an error without any ID | code |
| F-3 | bybit `SubmitOrder` | a market sell sends `marketUnit=quoteCoin` with a base quantity, so selling 1 BTC asks to sell 1 USDT worth | use the base unit for both sides | code, checked in the v5 docs |
| F-4 | bybit `CancelOrders` | sends `order.Market.Symbol`, which is empty for orders returned by a query | use `order.Symbol` | code |
| F-5 | okex `BatchCancelOrderRequest.Do`, `BatchPlaceOrderRequest.Do` | neither `code` nor `sCode` is checked, so a failed cancel returns no error; the batch is not split either (venue limit of 20) | collect the error of each order, split the batch | repro |
| F-6 | okex `SubmitOrder` | `ReduceOnly` is only sent in hedge mode, which is off by default, so a close in net mode can open the opposite position | set `reduceOnly` in net mode | repro |
| F-7 | okex `SubmitOrder` | `TimeInForce` IOC/FOK overwrites the type of a market order | apply it to limit orders only | repro |
| F-8 | okex `toLocalSymbol` | a swap symbol that is not found falls back to the spot map, so a futures order can target the spot instrument | no fallback for SWAP | repro |
| F-9 | kucoin `PlaceOrderRequest` | the order type is sent as `ordType`; the other requests of the package use `type` | rename the parameter and regenerate, together with F-10 | repro, venue |
| F-10 | kucoin `SubmitOrder` | the stop price is never sent, so a stop limit order can become a plain limit order | reject stop orders until they are supported | repro, venue |
| F-11 | bitfinex `SubmitOrder` | `LimitMaker` is sent as a plain limit order without the post-only flag (4096); unknown types also become limit orders | set the flag, reject unknown types | code |
| F-12 | bitfinex `generate_symbol_map.go` | `WBTUSD` (wrapped BTC) and `WHBT:USD` map to the same global symbol, so an order can go to the wrong asset | fail on collisions in the generator | repro |
| F-13 | coinbase `SubmitOrder` | a sell stop uses `entry` (triggers at or above the stop price) and a buy stop uses `loss`, the reverse of a protective stop. The comments suggest it was intended: **ask the maintainer first** | sell `loss`, buy `entry` | code, venue |
| F-14 | max `Withdraw` | `AddressTag` is ignored without an error or a warning | find out how MAX stores the memo of a whitelisted address, then check it | code, venue |
| F-15 | bitget `SubmitOrder` | a market buy formats the quote amount with the base step size: with step 1, 10.9 USDT becomes 10 and 0.9 becomes 0 | format with the quote precision | repro |
| F-16 | backpack `parseClientOrderID` | accepts trailing text, so a UUID starting with `550e` becomes client ID 550, which can cancel another order | `strconv.ParseUint` | repro |
| F-17 | backpack `CancelOrders` | stops at the first error and leaves the other orders open | collect the errors and continue | repro |
| F-18 | max `CancelOrders` | returns at the first order without an ID, and only keeps the last error | collect the errors and continue | repro |
| F-19 | krakenfutures `formatQuantity` | contracts with a step above 1 are not rounded: with step 1000, 1234 is sent as is | `TruncateQuantity` before formatting | repro |

## Binance

| ID | where | issue | evidence |
|---|---|---|---|
| BN-1 | `toGlobalFuturesOrders` | the `futures.GetAlgoOrderResp` case is empty, so every queried algo order fails to convert: open orders return an error, closed ones are dropped silently. Fix together with BN-2 | repro |
| BN-2 | `queryFuturesOpenOrders`, `queryFuturesClosedOrders` | open algo orders are read from the history endpoint, and the time range is in milliseconds divided by 1e6, which gives 1970 | code |
| BN-3 | `Stream.dispatchEvent` | `ErrorEvent` is not dispatched, so a rejected login or subscription is invisible while `Auth` is still emitted | repro |
| BN-4 | `Stream.dispatchEvent` | `PartialDepthEvent` is not dispatched: subscribing to depth 5, 10, 20 or medium gives no book (used by `twap/v2` and `xgap`). The payload has no symbol | code |
| BN-5 | `Stream.dispatchEvent` | `MarginCallEvent`, `TwapUpdateEvent` and `OrderTradeLiteUpdateEvent` are parsed and dropped | code |
| BN-6 | `Stream.handleConnect` | the futures `/public` aux stream is started with `DialAndConnect`, which has no reconnector, so the book goes stale when it drops. `depthBuffers` is also accessed by two readers without a lock | code |
| BN-7 | `QueryOrderTrades` | has no futures branch, so a futures order ID is looked up in the spot trades | code |
| BN-8 | `New`, `timeSetterOnce` | the server time offset is only set on the first `Exchange` of the process, and never on `futuresClient2` or the websocket signatures | code |
| BN-9 | `margin_history.go` | loan, repay and liquidation history read a single page of 100, so older rows of a busy window are lost. `queryInterestPages` has the fix for interest | code |
| BN-10 | `OrderTrade.IsReduceOnly` | the JSON tag is `r`, Binance sends `R`; nothing reads the field yet | repro |
| BN-11 | `submitFuturesOrder`, `toGlobalOrder` | returned futures orders have no time, and orders from REST have no `StopPrice` | code |
| BN-12 | `get_margin_collateral_ratio_request.go` | the `go:generate` type name does not match the struct | code |

## MAX

| ID | where | issue | evidence |
|---|---|---|---|
| MAX-1 | `QueryKLines` | the error of the request is not checked, so a failure looks like "no data" | repro |
| MAX-2 | `toGlobalKLines` | `Closed` is inverted: finished klines are open and the current one is closed | repro |
| MAX-3 | `Stream.handleDebtEvent` | margin debt updates are stored and never emitted, so `Borrowed` can stay 0 | repro |
| MAX-4 | `QueryDepositHistory`, `QueryWithdrawHistory` | deduplicated by TxID, which is empty while processing, so several records collapse into one; use the UUID | repro |
| MAX-5 | `QueryDepositHistory`, `QueryWithdrawHistory` | the two page in opposite directions with the same `order=asc`; one of them can loop forever on a full page | repro with a simulated order, venue |
| MAX-6 | `QueryRewards` | sends the timestamp in seconds, the field is documented in milliseconds | code, venue |
| MAX-7 | `SubmitOrder`, `CancelOrdersByGroupID` | the group ID is reduced modulo `MaxInt32` on submit only, so canceling by the original ID misses | repro |
| MAX-8 | `Stream` | public trades are parsed and never emitted as `MarketTrade` | repro |
| MAX-9 | `toGlobalOrder`, `convertWebSocketOrderUpdate` | REST orders have no `StopPrice`; stream orders have no `IsWorking`, `OriginalStatus` and `IsMargin` | repro |
| MAX-10 | `maxapi/v3` `init` | with `MAX_API_KEY` set, importing the package calls the API synchronously and retries without a delay | code |
| MAX-11 | `maxapi/v3` `newClient` | key rotation never includes the main key, and panics when there is no numbered key | repro |
| MAX-12 | `recoverOrder` | a 4xx error does not stop the retry, so `SubmitOrder` can block for minutes | repro |
| MAX-13 | `privatechannel.go` | `borrowing_pool_quota` is subscribed by default and the parser rejects it, which logs an error for every message | repro, venue |
| MAX-14 | `Stream` | `account_snapshot` is handled as an update, so `OnBalanceSnapshot` never fires | code |
| MAX-15 | `pkg/cmd/cancel.go` | expects `CancelOrdersByGroupID(ctx, int64)`, MAX implements `uint32`, so `bbgo cancel-order` never uses it | code |

## OKX

| ID | where | issue | evidence |
|---|---|---|---|
| OKX-1 | `convertSubscription`, `parse.go` | book depths other than full give no book events: `books50-l2-tbt` and `bbo-tbt` are not parsed, `books5` only gives a book ticker (affects `xmaker`, `twap/v2`, `xgap`) | repro |
| OKX-2 | `getInstrumentType` | margin sessions trade with cross/isolated mode but query and subscribe as SPOT | code, venue |
| OKX-3 | loan, repay and deposit history | the `before` and `after` bounds are reversed | repro, venue |
| OKX-4 | kline stream | 6h and longer use the UTC+8 candles while REST uses UTC; 1w and 1mo are not valid channel names | repro, venue |
| OKX-5 | `QueryClosedOrders` | computes a clamped start time and sends the original one | repro |
| OKX-6 | `GetTickersRequest` | only accepts SPOT, so `QueryTickers` always fails in a futures session | repro |
| OKX-7 | `toGlobalTrade`, stream trades | REST turns a maker rebate into a cost (`Fee.Abs()`); stream trades never set `IsFutures` or `IsMargin` | repro |
| OKX-8 | `Stream` | `Close` does not close the nested kline stream | code |
| OKX-9 | `QueryKLines` | `options.Limit` is ignored | repro |
| OKX-10 | `okexapi` client | requests ignore the caller's context, and `GetOrderDetailsRequest` hides the error code and message | repro |

## KuCoin

| ID | where | issue | evidence |
|---|---|---|---|
| KC-1 | `QueryTicker`, `QueryTickers` | the symbol is not converted to the local format, and an error response without data causes a nil panic | repro |
| KC-2 | `APIResponse` | has no `Validate()`, so an API error becomes a JSON error; the package must be regenerated for the hook to work | repro |
| KC-3 | kline stream, `QueryKLines` | the `1d` interval panics; unsupported intervals silently become 1h; an `add` event without a previous candle emits an empty closed kline | repro |
| KC-4 | `Stream` order events | the status `match` is not handled, so a partly filled order is emitted as `NEW` and not working | repro |
| KC-5 | `symbols.go` | the static map misses newer symbols (SUI, PEPE, TON, ...), and the generator template does not compile | code |
| KC-6 | `Stream` balance events | updates of other account types overwrite the trading balance | repro, venue |
| KC-7 | open orders, closed orders, trades | only the first page is read | code |
| KC-8 | `QueryKLines` | ignores `EndTime` when `StartTime` is set | repro |
| KC-9 | `testdata/` | 17 recorded messages are not used by any test and have real-looking user, account and order IDs: replace the IDs when adding the tests | code |

## Bybit

| ID | where | issue | evidence |
|---|---|---|---|
| BB-1 | `QueryOrderTrades` | sends the order ID as `orderLinkId`, so missed fills are never found | code |
| BB-2 | `toGlobalTimeInForce`, `toLocalOrderType` | `PostOnly` is not supported: one such order makes the whole order query fail, and `LimitMaker` is rejected | repro |
| BB-3 | futures mode | accepted by the config but half wired: the step size is 0, so `FormatQuantity` hangs, and the order ID (a UUID) fails to parse after the order was placed. Reject it explicitly | repro |
| BB-4 | `SetPositionLevelRequest` | the response has no `Validate()`, so `SetLeverage` hides API errors | code |
| BB-5 | `QueryClosedOrders`, `QueryTrades` | a range over 7 days is cut to the **last** 7 days, so a batch sync loses the older part | code |
| BB-6 | `toGlobalMarket` | `MinPrice` and `MaxPrice` are set from notional limits, and `PricePrecision` is not taken from the tick size | code |
| BB-7 | book subscription | full and medium depth silently become depth 1 | repro |
| BB-8 | `market_info_poller.go` | the fee lock is held during HTTP calls and blocks the stream; polling never restarts after the first context ends | code |

## Bitget

| ID | where | issue | evidence |
|---|---|---|---|
| BG-1 | `Order.toGlobalTrade` | rejects the filled status, so the last fill of every order is missing from the stream | repro |
| BG-2 | `QueryClosedOrders`, `QueryTrades` | a single page of 100, newest first, so a batch sync skips the older records | code, venue |
| BG-3 | `processMarketBuyQuantity` | the REST and stream versions disagree, and both return 0 for a canceled order that was partly filled | code |
| BG-4 | stream pong | returned as a value while `StandardStream` expects a pointer, so every pong is emitted as a raw message | repro |

## Kraken

| ID | where | issue | evidence |
|---|---|---|---|
| KR-1 | `QueryClosedOrders` | covers 24h per call while `ClosedOrderBatchQuery` jumps 30 days on an empty page, so a sync loses most orders. Section 10 of `doc/development/exchange-kraken.md` is wrong about this | repro |
| KR-2 | history queries | stop at 50 pages without an error, which drops the oldest records | code |
| KR-3 | `krakenapi` client | nonces can arrive out of order with concurrent calls, and `ErrInvalidNonce` is never retried | code, venue |
| KR-4 | `toGlobalOrderType` | no case for `trailing-stop-limit` | code |

## Kraken Futures

| ID | where | issue | evidence |
|---|---|---|---|
| KF-1 | `Stream` positions | a closed position disappears from the message and is never cleared from the account | repro |
| KF-2 | `NewDemo` | only the REST host changes, the stream still connects to **production** | code |
| KF-3 | `SubmitOrder` | an order filled immediately is returned as `NEW` and working | repro |
| KF-4 | `toGlobalMarket` | a tick size below 1e-8 becomes 0 in the default build (PEPE) | repro |
| KF-5 | order conversion | stop market orders are reported as stop limit with price 0 | repro |

## Backpack

| ID | where | issue | evidence |
|---|---|---|---|
| BP-1 | `kLineEventToGlobalKLine` | a `1mo` subscription panics in the read goroutine and stops the process | repro |
| BP-2 | `QueryClosedOrders` | reads one page of 1000 in ascending order, so newer orders are never returned past that | repro |
| BP-3 | kline conversion | intervals without trades become closed klines with zero prices | repro |
| BP-4 | `QueryOrder` | the endpoint may only return resting orders, so waiting for a fill would never end | venue |

## Bitfinex

| ID | where | issue | evidence |
|---|---|---|---|
| BF-1 | `convertWallets` | funding and margin wallets overwrite the exchange balance, and a null available balance shows everything as locked | repro |
| BF-2 | `splitLocalSymbol` | wrong currencies for symbols like `DOTUSD` (DO/TSD) and for pairs without a stablecoin such as `ETHBTC` | repro |
| BF-3 | trade events | `te` and `tu` are both emitted: the first has no fee and the second is dropped as a duplicate, so the fee is lost; public trades count twice | code |
| BF-4 | kline stream | `KLineClosed` is never emitted, and `1d` is sent in lower case | repro |
| BF-5 | `QueryKLines` | `StartTime` and `EndTime` are ignored | code |
| BF-6 | book ticker | subscribes to a one-level book, so `OnBookTickerUpdate` never fires and it mixes with a full book subscription | code |
| BF-7 | `parseJsonArray` | the `"error"` case never matches because the raw value has quotes, so the venue's message is lost | repro |
| BF-8 | `toLocalSymbol` | `USDTUSD` and `USDCUSD` do not round trip, so their order and trade queries return nothing | repro |

## Coinbase

| ID | where | issue | evidence |
|---|---|---|---|
| CB-1 | kline driver | klines stop after the first reconnect, because the driver can only run once | repro |
| CB-2 | `queryOrdersByPagination` | `end_date` is exclusive, so the orders of the last day are missing | code, venue |
| CB-3 | `handleChangeMessage` | the emitted order has no status, and a self-trade change has price 0 | code |
| CB-4 | `toGlobalMarket` | `MaxQuantity` is a dummy value of 1.5 increments, which limits `xmaker` split hedges; a precision is off by one | repro |
| CB-5 | `toGlobalTicker` | `Last` is never set | repro |
| CB-6 | `CreateOrderRequest` | `LimitMaker` is rejected although `postOnly` exists; `GTT` is misspelled `GCC` in the valid values | repro |
| CB-7 | `active_order.go` | data race on the shared order, and the cleanup stops with the first caller's context | code |
| CB-8 | `Stream` | balance polling continues after `Close` | code |
| CB-9 | `QueryTrades` | panics with nil options | repro |
| CB-10 | `symbols.go` | the static map misses newer products, and the fallback keeps the dash | repro |

## Shared packages

| ID | where | issue | evidence |
|---|---|---|---|
| SH-1 | `retry.QueryOrderUntilFilled` | rejected and expired orders are not final, so it keeps retrying them | code |
| SH-2 | `batch/deposit.go`, `batch/withdraw.go` | records are identified by `TransactionID`, which can be empty while processing | code |
| SH-3 | `sandbox` `SubmitOrder` | a market order debits one side and never credits the other; a market buy without a price costs nothing | code |
| SH-4 | `sandbox` `matchOpenOrders` | iterates over `openOrders` without holding the lock | code |
| SH-5 | `batch/funding_fee.go` | futures income records are identified by time only, so two records with the same timestamp (two symbols, for example) collapse into one | code |
| SH-6 | `types.formatQuantity` | a zero step size gives an unbounded precision and hangs (see BB-3) | repro |

## Cleanup and tests

Not defects, in rough order of value.

- **MAX**: the recorded tests are skipped without credentials, so the offline
  coverage of the main package was 9%. Replay with dummy keys, as
  `newRecordedClient` in `maxapi/v3` does. Do this before refactoring.
- **Bybit**: no `exchange_test.go`. A request-body test would have caught F-3,
  F-4 and BB-1.
- **Kraken and Kraken Futures**: the two `stream.go` files share about 450 lines.
- **`retry`**: repetitive, and has no tests.
- **Dead code**: `bybitapi/v3` with its converters, Bybit
  `processMarketBuyQuantity`, the old KuCoin ping worker, unused constants and
  types in `maxapi`, `closedErrChan` in `batch/trade.go`, and Binance
  `QueryMarginBorrowHistory` and `DepthEntry`.
- **`fastjson`**: after #2935 nothing imports it; run `go mod tidy`.
