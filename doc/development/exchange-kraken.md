# Kraken Exchange — Spot vs Futures, and the Spot adapter

Notes on the Kraken APIs and on the Spot adapter (`pkg/exchange/kraken` +
`pkg/exchange/kraken/krakenapi`). Futures is not implemented; it is meant to be a separate
exchange package. This is the exchange-specific companion to `exchange-api-layer-guide.md`
(REST) and `exchange-stream-guide.md` (WebSocket). §1–§9 compare the two APIs; §10 records
what the Spot adapter does and why.

Compiled from docs.kraken.com on 2026-12-13. Items marked **unverified** are where the docs
are silent or contradict themselves; check them against the live API before relying on them.

Official docs: <https://docs.kraken.com/> (machine-readable index: <https://docs.kraken.com/llms.txt>)

---

## 1. Summary

Kraken Spot and Kraken Futures (officially "Derivatives") are **two separate systems**:
separate matching engines, hosts, path layouts, signing schemes, response envelopes, symbol
formats, rate-limit models and API keys. A Kraken integration is effectively two adapters
that can share only the WebSocket v2 message layer.

| Area | Spot | Futures (Derivatives) |
|---|---|---|
| REST host | `https://api.kraken.com` | `https://futures.kraken.com` |
| Demo | none self-service (UAT via account manager) | `https://demo-futures.kraken.com`, self-service, same API |
| Signing | `API-Key` / `API-Sign` | `APIKey` / `Authent` / `Nonce` |
| Envelope | `{"error": [...], "result": {...}}` | `{"result": "success", "serverTime": ...}` |
| BTC/USD symbol | `XXBTZUSD`, `XBT/USD`, `BTC/USD` | `PI_XBTUSD` (perp), `FI_XBTUSD_YYMMDD` (dated) |
| WebSocket | Spot WS v2 | Unified WS v2 (Derivatives WS v1 is retiring) |
| Rate limit | per-pair decaying counter, shared by REST/WS/FIX | 500 points / 10 s, fixed cost per endpoint |
| API key | created in Spot account settings | created in the Derivatives account, separate |

---

## 2. REST layout

### Spot

- Base `https://api.kraken.com/0`; public `/0/public/<Name>`, private `/0/private/<Name>`.
- Endpoint names are PascalCase.
- Public endpoints use GET. **Every private endpoint uses POST.**
- Public: `Time`, `SystemStatus`, `Assets`, `AssetPairs`, `Ticker`, `OHLC`, `Depth`, `Trades`,
  `Spread`, `GroupedBook`.
- Account: `Balance`, `BalanceEx`, `TradeBalance`, `OpenOrders`, `ClosedOrders`,
  `QueryOrders`, `OrderAmends`, `TradesHistory`, `QueryTrades`, `OpenPositions`, `Ledgers`,
  `QueryLedgers`, `TradeVolume`, `GetApiKeyInfo`.
- Trading: `AddOrder`, `AddOrderBatch`, `AmendOrder`, `EditOrder`, `CancelOrder`,
  `CancelOrderBatch`, `CancelAll`, `CancelAllOrdersAfter`, `GetWebSocketsToken`.
- Also: `Level3` (private market data), TWAP algo orders (`AddStrategy` ...), Earn,
  legacy funding (deposit/withdraw).
- Body encoding: the OpenAPI spec (<https://docs.kraken.com/openapi/spot-rest.yaml>) declares
  `application/json` for the private endpoints, and the authentication guide signs both a
  form body and a JSON body (`nonce + <json text>`). The adapter sends JSON, verified against
  a live key (2026-12-13).

### Futures

- Bases:
  - `https://futures.kraken.com/derivatives/api/v3/` — trading, account, market data
  - `https://futures.kraken.com/api/history/v2/` — account/market history
  - `https://futures.kraken.com/api/charts/v1/` — candles
- Endpoint names are lowercase.
- GET for reads (query parameters), POST/PUT for state changes (body parameters).
- Names seen in the rate-limit table: `sendorder`, `editorder`, `cancelorder`, `batchorder`,
  `cancelallorders`, `cancelallordersafter`, `openorders`, `orders/status`, `openpositions`,
  `accounts`, `fills`, `leveragepreferences`, `pnlpreferences`, `transfer`,
  `transfer/assets`, `transfer/subaccount`, `withdrawaltospotwallet`, `unwindqueue`,
  `self-trade-strategy`. History: `historicalorders`, `historicaltriggers`,
  `historicalexecutions`, `positions`, `accountlog`, `accountlogcsv`.
- **Unverified — full path list.** The reference index
  (<https://docs.kraken.com/exchange/api-reference/futures-rest.md>) lists categories only
  (Market Data, Instruments, Order Management, Account, Multi-Collateral, Fee Schedules,
  History/Candles/Analytics, Trading Settings, Subaccounts & Transfers, RFQs).

---

## 3. Signing — same primitives, different composition

Both use SHA-256 followed by HMAC-SHA512 keyed with the **base64-decoded** secret, and
base64-encode the result. The inputs are arranged differently, which is the easiest thing
to get wrong when sharing code between the two.

### Spot (<https://docs.kraken.com/exchange/guides/rest/authentication.md>)

```
sha    = SHA256(nonce + postData)
sign   = HMAC-SHA512(key = b64decode(secret), msg = uriPath + sha)
API-Sign = b64encode(sign)
```

- `uriPath` starts at `/0/private`, e.g. `/0/private/AddOrder`.
- `nonce` is a **body parameter**, not a header. It must strictly increase per API key
  (unsigned 64-bit) and cannot be reset lower. Repeated `EAPI:Invalid nonce` errors can
  lead to temporary bans. A nonce window can be configured on the key.
  Concurrent requests on one key therefore need a single nonce source.
- `otp` body parameter is required when 2FA is configured on the key (never for WS/FIX).
- The guide publishes a test vector (nonce `1616492376594`, path `/0/private/AddOrder`) —
  use it as a unit test.

### Futures (<https://docs.kraken.com/exchange/guides/futures/rest.md>)

```
sha    = SHA256(postData + nonce + endpointPath)
sign   = HMAC-SHA512(key = b64decode(secret), msg = sha)
Authent = b64encode(sign)
```

- Headers `APIKey`, `Authent`, and optional `Nonce` (milliseconds as a string is suggested).
- `postData` is `&`-joined `key=value`, and must be the **URL-encoded form exactly as sent**
  (the decoded form was phased out from 2025-10-01).
- **Unverified — `endpointPath`.** The example is `/api/v3/orderbook`, which suggests the
  `/derivatives` prefix is stripped, but the docs do not say so explicitly.
- No test vector is published.

---

## 4. Response envelope and errors

- Spot: `{"error": ["EGeneral:Invalid arguments"], "result": {...}}`. `error` is an array of
  strings; empty means success.
- Futures: `{"result": "success", "serverTime": "...", ...}` on success,
  `{"result": "error", "serverTime": "...", "error": "apiLimitExceeded"}` on failure;
  `error` is a single string.

The two need separate response wrappers.

---

## 5. Symbols

| | Spot REST | Spot WS v2 | Spot FIX | Futures |
|---|---|---|---|---|
| BTC/USD | `XXBTZUSD` (legacy), `XBT/USD`, `BTC/USD` | `BTC/USD` | `XBT/USD` | `PI_XBTUSD` |
| Assets | `XXBT`, `ZUSD` (altnames `XBT`, `USD`) | `BTC`, `USD` | | `XBT` |

- Spot `AssetPairs` returns `altname` and `wsname` per pair; build the mapping from it.
- Futures prefixes seen: `PI_` (perpetual inverse), `FI_` (fixed maturity, e.g.
  `FI_ETHUSD_210625`). **Unverified:** linear / multi-collateral (`PF_`) contracts are not
  described in the pages read.
- Bitcoin is `XBT` in most places and `BTC` in WS v2 — normalise it in one function.

---

## 6. WebSocket

| | Spot WS v2 | Derivatives WS v1 | Unified WS |
|---|---|---|---|
| URL | `wss://ws.kraken.com/v2`, private `wss://ws-auth.kraken.com/v2` | `wss://futures.kraken.com/ws/v1` | `wss://uws.kraken.com/v2/public`, `/v2/private` |
| Format | v2 (`method` / `channel`) | v1 (`event` / `feed`) | v2, same as Spot |
| Auth | token from REST `GetWebSocketsToken` (15 min) | signed challenge | token, same as Spot |
| Order entry | yes | **no** (streaming only) | yes |
| Status | current | **removed 2027-03-01** | Derivatives only today; Spot planned Q1 2027 |

- Spot v2 channels: `book`, `level3`, `ticker`, `trade`, `ohlc`, `instrument`, `executions`,
  `balances`. Methods: `add_order`, `amend_order`, `cancel_order`, `batch_add`,
  `batch_cancel`, `cancel_all`, `cancel_after`, `ping`.
- Unified WS adds `asset_class` (`spot` / `derivatives`) to `book`, `trade` and `executions`;
  other channels are derivatives-only; `balances` and `ledgers` reject `asset_class`.
- **Derivatives API keys do not work on the Unified WS.** It needs a Spot API key with the
  "Access WebSocket API" permission to obtain the token.
- Derivatives WS v1 challenge signing, for reference only:
  `b64encode(HMAC-SHA512(b64decode(secret), SHA256(challenge)))`.
- Ping at least every 60 s. Limits: 100 connections, 100 requests per second.

---

## 7. Rate limits

### Spot (<https://docs.kraken.com/exchange/guides/general/ratelimits.md>)

- Per-pair counter; threshold 60 / 125 / 180 by tier, decaying 1 / 2.34 / 3.75 per second.
- Open orders per pair: 60 / 80 / 225 by tier.
- REST, WebSocket and FIX **share** one account-level budget.
- Error: `EOrder:Rate limit exceeded`.

### Futures (<https://docs.kraken.com/exchange/guides/futures/ratelimits.md>)

- `/derivatives`: 500 points per 10 s; public endpoints are free.
  `sendorder` / `editorder` / `cancelorder` 10, `batchorder` 9 + batch size,
  `accounts` / `openpositions` / `openorders` 2, `fills` 2 (25 with `lastFillTime`),
  `cancelallorders` / `cancelallordersafter` 25, `transfer` 10 (100 to/from Spot),
  `withdrawaltospotwallet` 100, `unwindqueue` 200.
- `/history`: 100-token pool refilled at 100 per 10 min; most calls cost 1,
  `accountlog` 1–10 by `count`, `accountlogcsv` 6.
- REST is per account; FIX is per session and separate.
- Error: `apiLimitExceeded`.

A cost-weighted limiter is needed for Futures; Spot needs a per-pair decaying counter.

---

## 8. Keys, accounts and features

- Spot keys: <https://www.kraken.com/u/security/api>. Futures keys: Derivatives account →
  Settings → API → Create Key. They are separate credentials.
- Unified FIX 4.4 is the exception: one Spot FIX key trades both markets.
- Funds move between wallets through Futures `transfer` / `withdrawaltospotwallet`.
- Order types: Spot has limit, market, stop, take-profit, trailing stop, IOC, post-only.
  Futures has limit, market, stop, take-profit, IOC.
- Spot only: margin trading (`AssetPairs` leverage fields), TWAP, Earn, deposit/withdraw.
- Futures only: positions, leverage/PnL preferences, subaccounts (Spot subaccounts are
  institutional-only), unwind queue, multi-collateral.

---

## 9. Implications for a bbgo adapter

1. Two REST clients, e.g. `pkg/exchange/kraken/krakenapi` (Spot) and a separate Futures api
   package. Signing, envelopes and limiters are not shareable.
2. One v2 WebSocket parser for both: Spot connects to `ws.kraken.com/v2`, Futures to
   `uws.kraken.com/v2`. Do not build on the Derivatives WS v1.
3. A Futures session needs **two credentials**: a Derivatives key for REST and a Spot key
   for the Unified WS token. The session config has to carry both, or borrow the Spot
   session's key.
4. Symbol conversion has to handle `XXBTZUSD`, `BTC/USD` and `PI_XBTUSD`, plus `XBT`↔`BTC`.
5. Spot nonces must come from one monotonic source per key, shared across goroutines.

Before writing the Futures package, resolve its **unverified** items: the `endpointPath`
prefix, the full endpoint list, and linear (`PF_`) contracts.

---

## 10. Spot adapter implementation notes

### What is implemented

| Layer | Status |
|---|---|
| `krakenapi` REST | Time, Assets, AssetPairs, Ticker, Depth, OHLC; BalanceEx, AddOrder, CancelOrder, CancelAll, OpenOrders, ClosedOrders, QueryOrders, TradesHistory, QueryTrades, GetWebSocketsToken |
| `types.Exchange` | all methods; `CancelReplace` is cancel-then-create |
| `types.ExchangeOrderQueryService` | `QueryOrder` (by txid or client order id), `QueryOrderTrades` |
| `types.ExchangeTradeHistoryService` | `QueryTrades`, `QueryClosedOrders` |
| `types.ExchangeDepthQueryService`, `CustomIntervalProvider` | yes |
| Stream | WebSocket v2: book, ticker (book ticker), trade, ohlc; executions, balances |

Not implemented: kline tables for backtesting, AmendOrder, margin, the book checksum.

### Symbols: four names per pair

A pair is `BTC/USD` (display name: market data with `assetVersion=1`, and WebSocket v2),
`XBTUSD` (alternate name: order objects, and what AddOrder is sent), `XXBTZUSD` (internal
name: trade objects) and `XBT/USD` (`wsname`, WebSocket **v1** only). None can be derived
from the bbgo symbol, which is the display base and quote concatenated (`BTCUSD`): `XBT` vs
`BTC`, and only some assets carry the X/Z prefixes (`ETHUSDT` is its own internal name).

`symbolRegistry` (`symbols.go`) reads AssetPairs and Assets twice, with and without
`assetVersion=1`, and joins them on the alternate name, which is the same in both. Every
symbol or asset conversion goes through it, and `ensureSymbols` loads it on first use, so
nothing depends on `QueryMarkets` having been called. Only `currency`/`currency` pairs are
kept (no xStocks). Checked against the live list: 1438 pairs, no two on the same symbol.

### REST

- Private requests: POST with a JSON body. `NewAuthenticatedRequest` adds the nonce,
  marshals the body once and signs those exact bytes. The signing is tested against the
  documented example.
- Nonces are milliseconds, bumped by one on collision, so concurrent requests on one client
  never reuse one. Two processes sharing a key can still race: give each its own key.
- requestgen's `seconds` tag sends a JSON **string**; `start`/`end` are `*int64` so that they
  go out as numbers, as the API types them.
- The REST call counter is a cost-weighted limiter in the client (history calls cost 2,
  order calls 0); orders share a conservative limiter in the adapter, standing in for the
  per-pair matching engine counter.
- Order ids are strings (`OQCLML-BW3P3-BUCMWZ`): hashed (FNV-64) into `OrderID`, kept in
  `UUID`, as in the kucoin adapter. Every request uses the UUID.
- Every order is sent with `fciq`, so that the fee is always in the quote currency, which is
  what TradesHistory documents its `fee` to be.
- `cl_ord_id` must be a UUID or at most 18 ASCII characters; it is validated before sending.
- TradesHistory and ClosedOrders page newest first, with an exclusive `start`. A history
  query covers at most 24 hours, is paged through entirely and sorted oldest first; the
  batch queries move on by 24 hours when a window is empty.
- ClosedOrders is sent `closetime=close`. The default, `both`, requires the **open** time in
  the range as well, so an order opened before a window and closed in it is returned by no
  window at all: found against a live account, where it dropped an order from a sync.
- Cancelling a txid that does not exist answers `EOrder:Invalid order`, not
  `EOrder:Unknown order`; do not match on either to detect an already closed order.
- OHLC only serves the 720 most recent candles of an interval.

### Stream

- The private connection subscribes with a token minted over REST for every connection
  (a token is valid for subscribing for 15 minutes; an established subscription stays). The
  executions acknowledgement emits the auth event.
- **Book truncation.** After each update the client has to truncate the book to the
  subscribed depth: Kraken sends no removal for the levels pushed out. The stream keeps a
  local book per symbol and adds the truncated levels to the emitted update as zero volume,
  since a consumer merging updates would otherwise keep them forever.
- The book checksum is not verified: it is computed over the number text as written by the
  server, trailing zeros included, which `fixedpoint.Value` does not keep.
- **Execution reports are partial**: a `new` event can carry only the order id and the
  status. The stream merges the reports of each order (seeded by the open orders snapshot
  or the `pending_new` event) before converting; closed orders are dropped from the state.
- A trade report carries `order_status: partially_filled` even when it fills the order
  (`cum_qty` equal to `order_qty`); a separate `filled` report follows. So a fill is emitted as
  trade, PARTIALLY_FILLED (executed = quantity), FILLED. Wait for FILLED, not for
  executed = quantity, to treat an order as done.
- The balances channel has the total balance only, not the amount on hold, so balances come
  from REST BalanceEx: once on auth, and again (coalesced) after balance updates.
- A candle is closed when an update of the next interval arrives, or 2 seconds after its
  interval end, since a quiet market sends no update. The snapshot only seeds the open
  candle.
- Heartbeats arrive every second on an idle connection; they are parsed as pong events so
  they are not emitted as raw messages.

### Testing

`go test ./pkg/exchange/kraken/...` runs offline. The public fixtures are live captures;
the private ones follow the documented shapes. Against the live API:

```bash
TEST_KRAKEN_PUBLIC=1 go test ./pkg/exchange/kraken -run PublicIntegration   # REST, no key
TEST_KRAKEN_STREAM=1 go test ./pkg/exchange/kraken -run PublicIntegration   # WebSocket, no key
TEST_KRAKEN=1 go test ./pkg/exchange/kraken/... -run Private                # private, needs a key
```

The private tests read `KRAKEN_API_KEY` / `KRAKEN_API_SECRET` from the environment or from the
nearest `.env.local` up the directory tree (so the repository root's file works from a
worktree too), and never log them. They only read the account, except that
`TestExchange_PrivateOrderValidation` sends the AddOrder request of every supported order type
with `validate=true` (checked by Kraken, not created), and a real post-only order at half the
bid that is expected to fail for lack of funds; it skips that case when the account could pay.

`TEST_KRAKEN_ORDER=1` adds `TestExchange_PrivateOrderLifecycle`, which creates real orders: two
post-only buys of the minimum size at half the bid (`TEST_KRAKEN_ORDER_SYMBOL`, default
BTCUSDC, about 1.5 USDC each), checked on the executions channel, in the open orders, by order
id and client order id, in the amount held, and cancelled by order id and by client order id.
Verified 2026-12-13: `pending_new → new → canceled`, the `new` report carrying only the id and
status, the full cost held in the quote currency.

`TEST_KRAKEN_FILL=1` adds `TestExchange_PrivateFill`, which **spends money**: a market buy of
the minimum size (about 3 USDC on BTCUSDC, plus the fee), kept afterwards. It checks the trade
on the executions channel field by field against QueryOrderTrades and the trade history, the
filled order update, the balance snapshot that follows, and that the balances moved by exactly
the cost and the fee, the fee in the quote currency. Verified 2026-12-13.

## 11. Futures adapter implementation notes

`pkg/exchange/krakenfutures` is the `krakenfutures` exchange, separate from `kraken`: its own
api package (`krakenfuturesapi`), host, keys and wallet. Things that are easy to get wrong:

- **Signing path.** `Authent` hashes `postData + nonce + endpointPath`, with `endpointPath`
  stripped of `/derivatives` (the official Go SDK does the same) but the `/api/history/...`
  paths kept whole. `postData` is the query string of a GET and the form body of a POST/PUT,
  byte for byte as sent. The documented example secret has no base64 padding; both forms are
  accepted.
- **"success" is not acceptance.** `sendorder` answers `result: success` for a rejected order;
  the outcome is `sendStatus.status` (`placed`, or e.g. `insufficientAvailableFunds`,
  `postWouldExecute`). `cancelorder` likewise reports `cancelled`, `filled` or `notFound`.
- **The order book's bids are ascending** on the live api (the docs say descending): the best
  bid is the last entry. `QueryDepth` sorts both sides.
- **Instruments.** Only `flexible_futures` remain: `PF_` perpetuals and `FF_` fixed maturity
  contracts, all linear and USD-quoted, margined by the multi-collateral wallet. The inverse
  `PI_` / `FI_` contracts are gone. Markets are the perpetuals only, as `BASE+QUOTE`
  (`PF_XBTUSD` → `BTCUSD`; `/instruments` already reports `BTC`). `contractValueTradePrecision`
  can be negative: `PF_PEPEUSD` trades in multiples of 1000.
- **Two rate limit pools.** `/derivatives` is 500 points per 10 s (orders cost 10,
  `cancelallorders` 25, the rest 2); `/api/history` is a 100-token bucket refilled at 100 per
  10 minutes, so the trade and closed order queries page with the maximum page size (1000) and
  stop at a short page.
- **History.** The trades and closed orders come from `/api/history/v3/executions` and
  `/orders`, in unix milliseconds, paged by continuation token. A closed order is the last
  cancellation, rejection, or fully filling update of its id.
- **WebSocket.** The stream uses the Unified WebSocket (`wss://uws.kraken.com/v2/public` and
  `/private`); the Derivatives WebSocket v1 is retired on 2027-03-01. The frames are the Spot v2
  format, decoded by `pkg/exchange/kraken/krakenapi`, with `asset_class: derivatives` on the
  market channels and on executions / positions (balances is account wide and refuses it). The
  symbols are the contract symbols (`PF_XBTUSD`). The private token comes from the **Spot** REST
  `GetWebSocketsToken`, minted with a Kraken (spot) api key (`SetWebSocketCredentials`; the
  factory reads `<PREFIX>_WS_API_KEY` / `_WS_API_SECRET`, falling back to `KRAKEN_API_KEY` /
  `KRAKEN_API_SECRET`). A Derivatives key cannot mint it.
- **Derivatives executions** have no `pending_new`, and the fill that completes an order is a
  `trade` with `order_status: filled`, with no separate `filled` event. The trade id is the hash
  of `exec_id`, the execution UUID the history api also reports.
- **The positions channel sends no `type`** on the live api (the docs say snapshot / update);
  every message holds all the positions, and the first of a connection is the snapshot.
- **The balances channel covers every wallet** of the account, spot included, and has no
  available margin; its updates and the fills trigger a REST re-read of the flex wallet.
- **ohlc** takes 1, 5, 15, 30, 60, 240, 1440 and 10080 minutes: no 12h, which the charts api
  has.

### Testing

`go test ./pkg/exchange/krakenfutures/...` runs offline. Against the live api:

```bash
TEST_KRAKENFUTURES_PUBLIC=1 go test ./pkg/exchange/krakenfutures/...                # no key
TEST_KRAKENFUTURES_STREAM=1 go test ./pkg/exchange/krakenfutures -run Integration   # WebSocket
TEST_KRAKENFUTURES=1 go test ./pkg/exchange/krakenfutures/... -run Private           # read only
TEST_KRAKENFUTURES=1 TEST_KRAKENFUTURES_ORDER=1 go test ./pkg/exchange/krakenfutures -run Lifecycle
```

The private tests read `KRAKENFUTURES_API_KEY` / `KRAKENFUTURES_API_SECRET`, a **Derivatives**
api key (a spot key answers `authenticationError`), from the environment or `.env.local`, and
never log them. `KRAKENFUTURES_DEMO=1` points them at `demo-futures.kraken.com`, whose accounts
are free. The lifecycle test places a post-only buy of the minimum size 20% under the bid and
cancels it. The private stream test needs no Derivatives key, only `KRAKEN_API_KEY` /
`KRAKEN_API_SECRET` to mint the token; it subscribes and places nothing. Verified 2026-12-14:
the executions, positions and balances subscriptions are accepted.
