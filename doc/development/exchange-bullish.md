# Bullish Exchange — API notes for the bbgo adapter

Notes on the Bullish trading API, collected before writing `pkg/exchange/bullish`. Read them
before touching the adapter: several behaviours differ from what the docs (or the other
exchanges in bbgo) would suggest, and the ones marked **verified** were checked against the live
API on 2026-12-25. Every request of `bullishapi`, the private ones and the order commands
included, was run against the live API on 2026-12-31 (section 7.5).

Sources:

- Developer docs: <https://docs.exchange.bullish.com/>
- Raw specifications (OpenAPI for REST, AsyncAPI for the WebSockets):
  <https://docs.exchange.bullish.com/api-specifications>. These are the most precise reference;
  the HTML pages are generated from them.
- Official samples: <https://github.com/bullish-exchange/api-examples> (Python, Java, C#). The
  signing code there is the ground truth where the prose is ambiguous.

---

## 1. Summary

| Area | Bullish |
|---|---|
| REST base | `https://api.exchange.bullish.com/trading-api` |
| Sandbox | `https://api.simnext.bullish-test.com/trading-api` ("simnext"), same API |
| Auth | HMAC (or ECDSA) api key → **login** → JWT (24 h) as `Authorization: Bearer` |
| Command signing | `BX-SIGNATURE` / `BX-TIMESTAMP` / `BX-NONCE` on every order command |
| Account scope | every private call names a `tradingAccountId` |
| Envelope | none: bare JSON on success, `{errorCode, errorCodeName, message}` on failure |
| Markets | one API for `SPOT`, `PERPETUAL`, `DATED_FUTURE`, `OPTION` |
| BTC/USDC symbol | `BTCUSDC` (spot), `BTC-USDC-PERP` (perpetual) |
| WebSocket | JSON-RPC 2.0, one endpoint per data kind, **no candle channel** |
| Order entry | REST only; an accepted command is only *acknowledged*, not executed |
| Rate limit | 50 req/s per category, 500 req / 10 s per IP (429 blocks the IP for 60 s) |

The order book is a hybrid of a central limit order book and Bullish's AMM ("liquidity"): the
levels from REST and WebSocket include the AMM curve, which is why the depth shows long runs of
near-identical quantities one tick apart.

---

## 2. Hosts

| Environment | REST (`/trading-api` prefix) | WebSocket |
|---|---|---|
| Production, public | `https://api.exchange.bullish.com` | `wss://api.exchange.bullish.com` |
| Production, registered (whitelisted) | `https://registered.api.exchange.bullish.com` | `wss://registered.api.exchange.bullish.com` |
| Sandbox, public | `https://api.simnext.bullish-test.com` | `wss://api.simnext.bullish-test.com` |

The "registered" and "direct connect" hosts serve the same API to whitelisted or cross-connected
clients. The sandbox needs its own account and api key.

---

## 3. Authentication

### 3.1 Two steps: login, then sign commands

Bullish does not sign every request with the api key. Instead:

1. **Login** with the api key. `GET /trading-api/v1/users/hmac/login` with the headers
   `BX-PUBLIC-KEY`, `BX-TIMESTAMP` (ms), `BX-NONCE`, `BX-SIGNATURE` returns
   `{"authorizer": "...", "token": "<JWT>"}`.
2. Every private request carries `Authorization: Bearer <JWT>`. Requests that **change state**
   (create, cancel and amend orders, the `/v2/command` endpoint) additionally carry
   `BX-TIMESTAMP`, `BX-NONCE` and `BX-SIGNATURE` over the request.

The JWT is valid for **24 hours**, and the session is bound to the IP the login came from ("the
same IP must be used for the duration of the session"). The adapter has to log in lazily, keep
the token, and log in again before it expires or when a request comes back 401.

An HMAC key's JWT is valid for the trading endpoints only; custody needs an ECDSA key. bbgo only
needs trading, so the adapter supports HMAC keys. ECDSA (P-256, DER signature, base64, PEM
keys, login by a signed JSON `loginPayload`) can be added later behind the same client.

### 3.2 The two HMAC signatures are not the same

The login signature and the command signature are computed differently. The docs describe only
the second; the official samples (Python and Java agree) show both:

```text
login:    BX-SIGNATURE = hex(HMAC-SHA256(secret, timestamp + nonce + "GET" + "/trading-api/v1/users/hmac/login"))
command:  BX-SIGNATURE = hex(HMAC-SHA256(secret, hex(SHA256(timestamp + nonce + METHOD + path + body))))
```

- The command signature HMACs the **hex string** of the SHA-256 digest, not the raw digest.
- `body` is the exact JSON that is sent, with no spaces or newlines. Field order and `null`
  fields do not matter for the v2 endpoints (`/v2/orders`, `/v2/command`), but the bytes signed
  must be the bytes sent, so the client serializes the body once.
- `secret` is the HMAC secret as issued, used as raw UTF-8 bytes (no base64 decoding).
- `path` includes the `/trading-api` prefix.

### 3.3 Nonces

- `BX-NONCE` is an unsigned 64-bit integer that must **increase** per request, within the day's
  range from `GET /v1/nonce` (verified: `lowerBound` is the start of the UTC day in
  microseconds, `upperBound` the end of it). The samples use the current time in microseconds,
  which stays inside the range and increases across restarts. The client keeps a monotonic
  counter seeded from the clock.
- The login nonce is unrelated to the command nonce (the samples use epoch seconds for it).
- Commands sent concurrently can arrive out of order, and a nonce lower than the last accepted
  one is rejected. `BX-NONCE-WINDOW-ENABLED: true` accepts any unused nonce within 100 of the
  highest one seen. The adapter sets it, because strategies submit orders concurrently.
- Numeric identifiers (nonce, `clientOrderId`) must not have leading zeros.

### 3.4 Trading accounts

Every private endpoint takes a `tradingAccountId` (query parameter or body field), and one api
key can see several trading accounts. `GET /v1/accounts/trading-accounts` lists them, with
`isPrimaryAccount` (a **string** `"true"`/`"false"`), the fee rates per fee group and a
`rateLimitToken`. The adapter takes the account id from configuration and falls back to the
primary account. Sending the account's `rateLimitToken` as `BX-RATELIMIT-TOKEN` raises the
order rate limit for accounts on a higher tier.

---

## 4. Responses and errors

- No envelope. Success is the bare object or array.
- Failures carry an HTTP status (400, 401, 403, 404, 429, 500) and usually
  `{"errorCode": 96000, "errorCodeName": "RATE_LIMIT_EXCEEDED", "message": "..."}`.
- Parameter validation errors of the market data endpoints have a different shape
  (**verified**): `{"type": "HttpInvalidParameterException", "message": "HTTP_INVALID_PARAMETER: ..."}`.
- Query filter errors come back as `{"errorCode": 30001, "errorCodeName": "QUERY_FILTER_ERROR"}`.
- A request for an endpoint that does not exist, or an unsupported page size on some endpoints,
  can come back as **404 with an empty body** (verified on `/markets/{symbol}/trades?_pageSize=100`).

The client turns any non-2xx into an error carrying the status and whatever body there is.

### Pagination and filters

- Cursor pagination with `_pageSize` ∈ {5, 25, 50, 100} (default 25; anything else is
  `QUERY_FILTER_ERROR`, verified).
- `_metaData=true` changes the response shape from a bare array to
  `{"data": [...], "links": {"next": "...", "previous": "..."}}` (verified). Without it there is
  no way to get the next page.
- `links.next` is a full path; the cursor is its `_nextPage` query parameter.
- Time filters are `createdAtDatetime[gte]=...` / `[lte]` (ISO 8601 with milliseconds) or
  `createdAtTimestamp[gte]=...` (ms), with the brackets in the parameter name.

### Numbers and times

- Prices and quantities are decimal strings, already at the asset precision.
- Timestamps are epoch milliseconds, **usually as strings** (`"1798192107688"`), sometimes as
  numbers: `GET /v1/time` returns `"timestamp": 1798192107867` (verified). Decode with
  `types.MillisecondTimestamp`, which accepts both.
- The spec types the market precisions (`basePrecision`, `quotePrecision`, ...) as integers;
  the live API returns them as strings (`"basePrecision": "8"`, verified).
- The market `feeGroupId` is an integer in the spec and a string on the wire (verified).
- `statusReasonCode` is a string in REST responses and a number in the WebSocket examples.

---

## 5. Symbols and markets

`GET /v1/markets` (verified: ~1900 markets, 215 spot, 46 perpetual, 17 dated futures, the rest
options) returns everything, including expired and disabled markets:

| Market type | Symbol | Notes |
|---|---|---|
| `SPOT` | `BTCUSDC` | the same as the bbgo symbol |
| `PERPETUAL` | `BTC-USDC-PERP` | `contractMultiplier`, `settlementAssetSymbol` |
| `DATED_FUTURE` | `BTC-USDC-20250926` | `expiryDatetime` |
| `OPTION` | `BTC-USDC-20241004-70000-C` | strike, call/put |

Spot symbols map one to one onto bbgo symbols, so spot needs no symbol registry (unlike Kraken).
The adapter serves `SPOT` markets that are `marketEnabled` and skips the rest; the test markets
`DEMOONEDEMOTWO` can be ignored.

Market fields the adapter needs:

| bbgo `types.Market` | Bullish field |
|---|---|
| `PricePrecision` / `TickSize` | `pricePrecision` (string) / `tickSize` |
| `VolumePrecision` / `StepSize` | `quantityPrecision` (string) / `10^-quantityPrecision` |
| `MinQuantity` / `MaxQuantity` | `minQuantityLimit` / `maxQuantityLimit` |
| `MinNotional` | none; there is no minimum notional field |

---

## 6. Market data (REST)

| Need | Endpoint | Notes |
|---|---|---|
| server time | `GET /v1/time` | `timestamp` is a number |
| markets | `GET /v1/markets`, `/v1/markets/{symbol}` | |
| ticker | `GET /v1/markets/{symbol}/tick` | 24 h stats, best bid/ask; one symbol per call |
| depth | `GET /v1/markets/{symbol}/orderbook/hybrid` | levels `{price, priceLevelQuantity}`, `sequenceNumber` |
| public trades | `GET /v1/markets/{symbol}/trades` | latest 100 only, no paging |
| klines | `GET /v1/markets/{symbol}/candle` | see below |

### Candles (all verified)

- Query: `timeBucket` ∈ `1m 5m 30m 1h 6h 12h 1d` (`4h` is rejected), plus the
  `createdAtDatetime[gte]` and `[lte]` bounds, both **required**.
- **Both bounds are exclusive**, whatever the names say. `gte=00:00, lte=05:00` on `1h` returns
  the candles starting 01:00 to 04:00. Widen the window by a millisecond on each side.
- Results are **newest first**, at most 100 per page; more needs `_metaData=true` and the
  `_nextPage` cursor.
- `createdAtTimestamp` is the candle's open time. Volume is in the base asset; there is an
  `otcVolume` too. No quote volume, no trade count.
- History is long: 1m candles of 2025 are there.

The adapter maps the bbgo intervals onto these buckets and reports only them through
`SupportedInterval`.

---

## 7. Orders and trades (REST, private)

### 7.1 Creating, cancelling and amending orders

- Create: `POST /v2/orders`, `{"commandType": "V3CreateOrder", "symbol", "type", "side",
  "price", "stopPrice", "quantity", "timeInForce", "allowBorrow", "clientOrderId",
  "tradingAccountId"}`.
- The order `type` is `LIMIT`, `MARKET`, `STOP_LIMIT` or `POST_ONLY` on create, but orders come
  back with `LMT`, `MKT`, `STOP_LIMIT`, `POST_ONLY`. A post-only order is an order **type**, not
  a time-in-force flag.
- `timeInForce` ∈ `GTC`, `FOK`, `IOC` (`GTX` is for auction orders).
- `clientOrderId` is a **numeric** i64 as a string. bbgo's client order ids are free text, so
  the adapter has to generate a numeric one, or reject a non-numeric one.
- The response is an acknowledgement: `{"message": "Command acknowledged - CreateOrder",
  "orderId", "clientOrderId", "requestId"}`. The order may not be queryable for a short while,
  and it can still be rejected after the acknowledgement. Its final state arrives on the
  private `orders` topic or from `GET /v2/orders/{orderId}`.
- Cancel and the other commands go to `POST /v2/command` with a `commandType`:
  `V3CancelOrder` (by `orderId` or `clientOrderId`, plus `symbol`), `V1CancelAllOrders`,
  `V1CancelAllOrdersByMarket`, `V1DelayedCancelAllOrders` (a dead man's switch),
  `V1AmendOrder` (price, quantity, type of an unfilled GTC limit order).
- `allowBorrow: true` turns a spot order into a margin order.

### 7.2 Querying orders and trades

| Need | Endpoint | Window |
|---|---|---|
| open / recent orders | `GET /v2/orders?status=OPEN` | **last 24 hours only** |
| one order | `GET /v2/orders/{orderId}`, `/v2/orders/client-order-id/{id}` | |
| order history | `GET /v2/history/orders` | 7-day window per call, last 90 days |
| recent trades | `GET /v1/trades` | last 24 hours |
| trade history | `GET /v1/history/trades` | 7-day window per call, last 90 days |

The order status is `OPEN`, `CLOSED` (fully filled), `CANCELLED` or `REJECTED`, with a
`statusReason` and a `statusReasonCode`. A partially filled order is `OPEN` with
`quantityFilled > 0`; a cancelled partial fill is `CANCELLED` with `quantityFilled > 0`.

**Verified:** the order history does not follow that. `GET /v2/history/orders` reports a
cancelled order as `CLOSED` with `statusReason: "User cancelled"` (code 6005), while
`GET /v2/orders/{orderId}` reports the same order as `CANCELLED`. A filled order is `CLOSED`
in both, with reason "Executed" (6002) on `/v2/orders` and "Filled" (6015) in the history.
The `status=CANCELLED` filter finds the cancelled orders on `/v2/orders` and none in the
history. So `CLOSED` short of its quantity means cancelled; the adapter maps it that way.
Reason codes seen: 6001 Open, 6002 Executed, 6005 User cancelled, 6015 Filled,
3005 Insufficient balance.

The spec says of `GET /v2/orders`: "Only the last 24 hours of data is available for querying".
So an order still open after 24 hours is probably missing from `status=OPEN`. That is not
verified yet; until it is, `QueryOpenOrders` should be treated as the open orders of the last
day.

### 7.3 Fees

**Verified:** on an order, `baseFee` and `quoteFee` are fee **rates**, not amounts (the spec
says "fee rate that will be charged upon trade execution"): a live order reads `0.00005` on
the side it pays in and `0` on the other, and `-1` once rejected. `bullishapi.Order` names them
`BaseFeeRate` and `QuoteFeeRate`. The amounts are on the trades: a buy pays in the quote
asset, a sell pays in the **base** asset (a 0.0001 BTC sell paid `baseFee` 0.00000001 BTC).

Orders and trades carry `baseFee` and `quoteFee` (one of them non-zero) and, for trades,
`tradeRebateAmount` with `tradeRebateAssetSymbol`. The account's rates are in the
`tradeFeeRate` list of the trading account, per `feeGroupId` of the market.

### 7.4 Balances

`GET /v1/accounts/asset?tradingAccountId=...` lists `availableQuantity`, `lockedQuantity`,
`borrowedQuantity`, `loanedQuantity` per asset. **Verified:** an account that holds nothing
gets `[]`, while the WebSocket `assetAccounts` snapshot of the same account lists every asset
(109 on 2026-12-31) with zero quantities. Do not read an empty REST list as an error.

### 7.5 Live verification of the order commands (verified, 2026-12-31)

`TestClient_Integration` in `bullishapi` runs every request against production. The order
commands only run with `TEST_BULLISH_ORDERS=1`, and the real trades with
`TEST_BULLISH_FILLS=1` as well.

On an unfunded account:

- The HMAC login, the command signature and `BX-RATELIMIT-TOKEN` are accepted on all five
  commands (`V3CreateOrder`, `V1AmendOrder`, `V3CancelOrder`, `V1CancelAllOrdersByMarket`,
  `V1CancelAllOrders`).
- A limit buy with no funds is **acknowledged** (HTTP 200, with an `orderId`), then shows up as
  `REJECTED`, `statusReason: "Insufficient balance"`, `statusReasonCode: "3005"` within a
  second. A balance check never fails the submit call itself.
- Amending or cancelling that rejected order is acknowledged too. A command acknowledgement
  says nothing about the order; only the order's state does.
- The acknowledgement carries `message`, `requestId`, `orderId` and `clientOrderId`, and no
  `commandType`. The cancel-all commands send `orderId` and `clientOrderId` as `null`.
- `GET /v2/orders/{unknown id}` is a 404 with an empty body.

On a funded account:

- A resting limit buy is `OPEN` (6001), is listed by `GET /v2/orders?status=OPEN`, and locks
  a little more quote than its notional: 2.5352 USDC for 0.0001 BTC at 24350, against a
  notional of 2.435.
- `V1AmendOrder` changes the price in place. The order keeps its `orderId` **and** its
  `clientOrderId`, and stays `OPEN`.
- `V3CancelOrder` turns it `CANCELLED`, "User cancelled" (6005), within a second.
- A `MARKET` buy's `quantity` is in the **base** asset: 0.00011 BTC filled 0.00011 BTC. The
  order reads back as type `MKT`, `CLOSED`, "Executed" (6002), with `price` 0.
- A sell of the whole base balance is rejected with "Insufficient balance". 0.00011 and
  0.00010989 out of 0.00011 BTC were rejected; 0.0001 filled. A sell pays its fee in the base
  asset, so leave headroom when selling everything.
- The trades of an order are on `GET /v1/trades?orderId=` at once, and in
  `GET /v1/history/trades` within seconds. `isTaker` is set, and `clientOrderId` matches the
  order's.

Still unverified: whether a resting order older than 24 hours is still returned by
`GET /v2/orders?status=OPEN` (the spec says the endpoint only covers the last 24 hours, which
suggests not), maker fills, and partial fills.

---

## 8. WebSocket

### 8.1 Protocol

- One WebSocket **per data kind**, all under `/trading-api/v1/`:

  | Path | Topics |
  |---|---|
  | `market-data/orderbook` | `l1Orderbook`, `l2Orderbook` (per symbol) |
  | `market-data/trades` | `anonymousTrades` (per symbol) |
  | `market-data/tick` | `tick` (per symbol) |
  | `private-data` | `orders`, `trades`, `assetAccounts`, `tradingAccounts`, `derivativesPositionsV2`, ... |

  A bbgo stream that wants book and trades needs two connections.
- Messages are JSON-RPC 2.0: `{"jsonrpc": "2.0", "type": "command", "method": "subscribe",
  "params": {"topic": "l2Orderbook", "symbol": "BTCUSDC"}, "id": "<unique>"}`. The reply is
  `{"id", "result": {"responseCode": "200", ...}}` or `{"id", "error": {...}}`.
- Data arrives as `{"type": "snapshot" | "update", "dataType": "V1TALevel2", "data": ...}`.
  The `dataType` names the payload.
- An idle connection is closed after **5 minutes**; send `keepalivePing` periodically. The
  pong's `responseCode` is a number, unlike every other response (verified).
- Up to 100 public connections per IP, 10 authenticated connections per api key.

### 8.2 Market data (verified)

- **`l2Orderbook` is always a full snapshot.** Every message has `"type": "snapshot"` and
  carries the top 200 levels per side as a flat array `[price, qty, price, qty, ...]`. There
  are no diffs to apply. `sequenceNumberRange: [first, last]` covers the book events folded into
  the message, and consecutive messages are contiguous (`next.first == prev.last + 1`), so a gap
  in the ranges means a lost message.
- `l1Orderbook` sends `bid: [price, qty]` and `ask: [price, qty]`, a snapshot and then updates.
- `anonymousTrades` sends the latest 100 trades as a snapshot, then batches:
  `data.trades: [...]`. Each trade has `side` and `isTaker`.
- `tick` sends the 24 h ticker, about every 2 seconds.
- **There is no candle channel.** The stream has to build klines from the public trades (the
  way the Coinbase adapter does with `pkg/core/klinedriver`), or poll the candle endpoint.

### 8.3 Private data

- Authentication is a cookie on the handshake: `Cookie: JWT_COOKIE=<JWT>`. A missing token
  drops the TCP connection; an invalid one answers 401 and clears the cookie.
- `?tradingAccountId=<id>` on the URL sets the default account, or each subscription names
  one in `params.tradingAccountId`.
- Topics used by the adapter: `orders` (`V1TAOrder`), `trades` (`V1TATrade`), `assetAccounts`
  (`V1TAAssetAccount`). Each sends a snapshot (an array) and then updates (one object each).
- The documented payloads are partly older than REST v2 (`handle` instead of `clientOrderId`,
  `margin` instead of `allowBorrow`), so the parser accepts both.
- When the JWT expires, the connection has to be re-established with a fresh token.
- **Verified:** the `orders` snapshot lists the recent orders, closed ones included, and the
  `trades` snapshot replays the recent trades. The adapter emits only the open orders of the
  snapshot and none of its trades: replaying them would feed old fills to the strategies on
  every connect. Updates arrive within the same second as the REST state: an order goes
  NEW then FILLED or CANCELED, with the trade and the balance changes.

---

## 9. Rate limits

- Public endpoints are limited per IP, and so is everything else: 500 requests per 10 seconds,
  and a 429 blocks the IP for **60 seconds**. Staying well below is worth more than retrying.
- Private endpoints: 50 req/s for the unauthenticated category (login), 50 req/s for `/orders`,
  50 req/s for the rest, each per trading account, higher with `BX-RATELIMIT-TOKEN`.
- A separate global limit protects the matching engine: `x-ratelimit-global-breach: true`,
  error `96001 GLOBAL_RATE_LIMIT_EXCEEDED`.
- Every response carries `x-ratelimit-limit`, `x-ratelimit-remaining`, `x-ratelimit-reset`.

---

## 10. Implications for the adapter

- **One package, `pkg/exchange/bullish`.** Spot and derivatives share the host, the auth and
  the endpoints (unlike Kraken), so derivatives can come later in the same package. The first
  version serves spot.
- **The REST client owns the session.** It logs in on first use, caches the JWT and the
  authorizer, logs in again ahead of the 24 h expiry and after a 401, and serializes logins.
  The stream asks the client for the token.
- **Two credentials plus an account.** `BULLISH_API_KEY`, `BULLISH_API_SECRET` and an optional
  trading account id (`BULLISH_TRADING_ACCOUNT_ID`); without it the adapter uses the primary
  trading account.
- **Order submission is asynchronous.** `SubmitOrder` returns the order as `NEW` with the
  acknowledged id; fills and the final state come from the stream.
- **Client order ids are numeric.** The adapter generates one when the strategy does not set
  it, and rejects one that is not a positive i64.
- **Klines are built from trades on the stream**, and `QueryKLines` pages the candle endpoint
  newest first with the exclusive bounds widened.
- **Order and trade history are windowed** (24 h, then 7-day pages up to 90 days back); the
  `ExchangeTradeHistoryService` methods page through the windows.

Planned pull requests, stacked:

1. these notes;
2. `bullishapi`: the REST client, login and signing, public and private requests, decode tests
   on recorded responses;
3. the exchange: `types.Exchange`, order query and trade history services, conversions;
4. the stream: market data (book, trades, klines built from trades, ticker) and user data
   (orders, trades, balances), plus the factory registration.

---

## 11. Adapter implementation notes

### What is implemented

| Layer | Status |
|---|---|
| `bullishapi` REST | time, nonce, markets, tick, hybrid order book, market trades, candles; HMAC login, trading accounts, asset accounts, create order, cancel order / all / all by market, amend, orders, order history, order by id and client order id, trades, trade history |
| `types.Exchange` | all methods; `CancelReplace` is cancel-then-create |
| `types.ExchangeOrderQueryService` | `QueryOrder` (by order id or client order id), `QueryOrderTrades` |
| `types.ExchangeTradeHistoryService` | `QueryTrades`, `QueryClosedOrders` |
| `types.ExchangeDepthQueryService`, `CustomIntervalProvider` | yes |
| Stream | public: book (`l2Orderbook`), book ticker (`l1Orderbook`), market trades, klines built from trades; private: orders, trades, balances |
| Factory | `bullish`, with `BULLISH_API_KEY`, `BULLISH_API_SECRET`, optional `BULLISH_TRADING_ACCOUNT_ID` and `BULLISH_DEMO=1` for simnext |

### Choices worth knowing

- **Trading account.** `New(key, secret, tradingAccountID)`; an empty id resolves, on the first
  private call, to the primary trading account of the key (or its only account). The account's
  `rateLimitToken` is picked up at the same time.
- **Markets.** Only `SPOT` markets that are enabled for spot trading are returned. The markets
  are cached for the trade conversion, which needs the base and quote assets for the fee
  currency.
- **Client order ids.** An empty `ClientOrderID` gets a generated one (the clock in
  microseconds, kept unique); a non-numeric one is rejected, as the Bitfinex adapter does,
  rather than silently replaced, because strategies match their orders by it.
- **Order types.** `LIMIT`, `LIMIT_MAKER` (`POST_ONLY`), `MARKET` and `STOP_LIMIT`; time in force
  `GTC`, `IOC`, `FOK`. Margin (`allowBorrow`) is not sent.
- **History.** `QueryTrades` and `QueryClosedOrders` read one 7-day window at a time, within the
  90-day retention, and move on to the next window while a window is empty. The batch sync
  treats an empty result as "nothing here" and jumps ahead (by 24 h for trades, by 30 days for
  closed orders), so an empty short window would otherwise skip data.
- **Klines.** `QueryKLines` pages the candle endpoint (newest first) and returns oldest first.
  Without a start time it returns the `Limit` latest klines up to the end time; the candle that
  is still open comes back with `Closed = false`.
- **Rate limits.** Shared limiters keep orders at 20/s and queries at 10/s, well below the
  50/s per category and the per-IP limit whose 429 blocks the IP for a minute.

### Stream

- **Two connections for one public stream.** Book and book ticker subscriptions go to the order
  book WebSocket, which is the stream's own connection; market trades and klines need the
  trades WebSocket, opened as a second `types.StandardStream` that shares the parser and the
  dispatcher (the binance futures auxiliary stream pattern). With no book subscription, the
  trades WebSocket is the only connection. The ticker channel is not supported yet.
- **The book is a snapshot every time.** Each `l2Orderbook` message becomes `EmitBookSnapshot`;
  there are no `EmitBookUpdate`s. A gap in the sequence ranges is logged, and repaired by the
  next message anyway.
- **Klines are built from the market trades** with `pkg/core/klinedriver`, one driver per
  symbol, started once from `Connect` and kept across reconnects. The first kline after
  connecting is partial, and a trade that arrives after its minute has been closed is lost, so
  the built klines can differ slightly from the candles `QueryKLines` returns. Strategies that
  need the exchange's candles should query them.
- **The trade snapshot is history.** The latest 100 trades sent on subscription are remembered,
  not emitted; after a reconnect, the snapshot's trades newer than the last one emitted fill the
  gap. Trades are emitted oldest first, deduplicated by trade id.
- **Private authentication is the handshake.** `types.StandardStream` gained
  `SetHeaderCreator`, which the stream uses to send `Cookie: JWT_COOKIE=<JWT>` on every dial
  (so a reconnect after the session renewal sends the new token). A refused token fails the
  handshake, so the stream emits `Auth` once connected. It subscribes to `trades`, `orders` and
  `assetAccounts`, in that order; the `assetAccounts` snapshot is the balance snapshot, so no
  REST call is needed.
- **Keepalive.** A `keepalivePing` command every 30 seconds keeps Bullish from closing an idle
  socket after 5 minutes, and its pong keeps the read deadline of a quiet private stream from
  expiring.

### Testing

- `bullishapi`: decode tests on recorded public responses, `MockTransport` tests of the
  session and signing, and a live integration test of every request (`TEST_BULLISH=1`,
  `BULLISH_API_KEY`, `BULLISH_API_SECRET`, optional `BULLISH_TRADING_ACCOUNT_ID`; skipped in
  CI). It only reads unless `TEST_BULLISH_ORDERS=1` and `TEST_BULLISH_FILLS=1` are set; see
  section 7.5.
- `bullish`: `MockTransport` tests of every method, parser tests on WebSocket messages captured
  live, and stream tests against a local WebSocket server (the two public connections, the
  private cookie and subscriptions). The public methods and the public stream were also run
  against the live API.
- The private paths were run against a funded live account on 2026-12-31:
  - `SubmitOrder` with limit GTC, market and limit IOC orders, then `QueryOpenOrders`,
    `QueryOrder` by order id and by client order id, and `CancelOrders`.
  - `QueryOrderTrades`, `QueryTrades`, `QueryClosedOrders` and `QueryAccountBalances`.
  - The private stream, with its order, trade and balance updates.
- Before relying on long-lived orders, check whether `GET /v2/orders?status=OPEN` returns an
  order opened more than 24 hours ago.
