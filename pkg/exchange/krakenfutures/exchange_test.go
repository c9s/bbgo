package krakenfutures

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

// testSecret is the example secret of the Derivatives REST guide.
const testSecret = "rttp4AzwRfYEdQ7R7X8Z/04Y4TZPa97pqCypi3xXxAqftygftnI6H9yGV+OcUOOJeFtZkr8mVwbAndU3Kz4Q+eG" // pragma: allowlist secret

func readTestdata(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(data)
}

func num(s string) fixedpoint.Value {
	return fixedpoint.MustNewFromString(s)
}

// mockServer answers the api paths with the fixtures and records the requests.
type mockServer struct {
	t         *testing.T
	transport *httptesting.MockTransport

	mu      sync.Mutex
	queries map[string]url.Values
	bodies  map[string]url.Values
}

func (m *mockServer) handle(method, path, fixture string) {
	h := func(req *http.Request) (*http.Response, error) {
		m.mu.Lock()
		m.queries[path] = req.URL.Query()
		if req.Body != nil {
			data, _ := io.ReadAll(req.Body)
			m.bodies[path], _ = url.ParseQuery(string(data))
		}
		m.mu.Unlock()
		return httptesting.BuildResponseString(http.StatusOK, readTestdata(m.t, fixture)), nil
	}

	switch method {
	case http.MethodGet:
		m.transport.GET(path, h)
	case http.MethodPost:
		m.transport.POST(path, h)
	case http.MethodPut:
		m.transport.PUT(path, h)
	}
}

func (m *mockServer) query(path string) url.Values {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.queries[path]
}

func (m *mockServer) body(path string) url.Values {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bodies[path]
}

func newTestExchange(t *testing.T) (*Exchange, *mockServer) {
	t.Helper()

	ex, err := New("my-key", testSecret)
	require.NoError(t, err)

	m := &mockServer{t: t, transport: &httptesting.MockTransport{}, queries: map[string]url.Values{}, bodies: map[string]url.Values{}}
	m.handle(http.MethodGet, "/derivatives/api/v3/instruments", "instruments.json")
	m.handle(http.MethodGet, "/derivatives/api/v3/tickers", "tickers.json")
	m.handle(http.MethodGet, "/derivatives/api/v3/orderbook", "orderbook.json")
	m.handle(http.MethodGet, "/api/charts/v1/trade/PF_XBTUSD/1h", "candles.json")
	m.handle(http.MethodGet, "/derivatives/api/v3/accounts", "accounts.json")
	m.handle(http.MethodGet, "/derivatives/api/v3/openorders", "openorders.json")
	m.handle(http.MethodGet, "/derivatives/api/v3/openpositions", "openpositions.json")
	m.handle(http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder.json")
	m.handle(http.MethodPost, "/derivatives/api/v3/cancelorder", "cancelorder.json")
	m.handle(http.MethodPost, "/derivatives/api/v3/orders/status", "orders_status.json")
	m.handle(http.MethodGet, "/api/history/v3/executions", "history_executions.json")
	m.handle(http.MethodGet, "/api/history/v3/orders", "history_orders.json")

	ex.client.HttpClient.Transport = m.transport
	return ex, m
}

func TestNew(t *testing.T) {
	ex, err := New("", "")
	require.NoError(t, err)
	assert.Equal(t, types.ExchangeKrakenFutures, ex.Name())
	assert.True(t, ex.GetFuturesSettings().IsFutures, "always in futures mode")

	_, err = New("key", "not base64!")
	assert.Error(t, err)
}

func TestQueryMarkets(t *testing.T) {
	ex, _ := newTestExchange(t)

	markets, err := ex.QueryMarkets(context.Background())
	require.NoError(t, err)

	// the FF_ fixed maturity contract is not a market
	assert.Len(t, markets, 3)
	assert.NotContains(t, markets, "ETHUSD_261225")

	btc := markets["BTCUSD"]
	assert.Equal(t, "PF_XBTUSD", btc.LocalSymbol)
	assert.Equal(t, "BTC", btc.BaseCurrency)
	assert.Equal(t, "USD", btc.QuoteCurrency)
	assert.Equal(t, num("1"), btc.TickSize)
	assert.Equal(t, 0, btc.PricePrecision)
	assert.Equal(t, num("0.0001"), btc.StepSize)
	assert.Equal(t, 4, btc.VolumePrecision)
	assert.Equal(t, num("0.0001"), btc.MinQuantity)

	pepe := markets["PEPEUSD"]
	assert.Equal(t, num("1000"), pepe.StepSize, "a negative precision: multiples of 1000")
	assert.Equal(t, 0, pepe.VolumePrecision)
}

func TestSymbolRegistry(t *testing.T) {
	ex, _ := newTestExchange(t)
	require.NoError(t, ex.ensureSymbols(context.Background()))

	local, err := ex.symbols.toLocalSymbol("BTCUSD")
	require.NoError(t, err)
	assert.Equal(t, "PF_XBTUSD", local)

	for _, name := range []string{"PF_XBTUSD", "pf_xbtusd"} {
		symbol, err := ex.symbols.toGlobalSymbol(name)
		require.NoError(t, err, name)
		assert.Equal(t, "BTCUSD", symbol)
	}

	_, err = ex.symbols.toGlobalSymbol("FF_ETHUSD_261225")
	assert.Error(t, err)

	assert.Equal(t, "BTC", toGlobalCurrency("xbt"))
	assert.Equal(t, "USD", toGlobalCurrency("usd"))
}

func TestQueryTickers(t *testing.T) {
	ex, _ := newTestExchange(t)

	tickers, err := ex.QueryTickers(context.Background())
	require.NoError(t, err)
	assert.Len(t, tickers, 2, "the fixed maturity contract and the index are skipped")

	btc := tickers["BTCUSD"]
	assert.True(t, btc.Buy.Compare(btc.Sell) < 0)
	assert.True(t, btc.Volume.Sign() > 0)
}

func TestQueryKLines(t *testing.T) {
	ex, m := newTestExchange(t)

	start := time.UnixMilli(1797181200000)
	klines, err := ex.QueryKLines(context.Background(), "BTCUSD", types.Interval1h, types.KLineQueryOptions{StartTime: &start, Limit: 3})
	require.NoError(t, err)

	q := m.query("/api/charts/v1/trade/PF_XBTUSD/1h")
	assert.Equal(t, "1797181200", q.Get("from"))
	assert.Equal(t, "3", q.Get("count"))

	require.Len(t, klines, 3)
	k := klines[0]
	assert.Equal(t, "BTCUSD", k.Symbol)
	assert.True(t, start.Equal(k.StartTime.Time()))
	assert.True(t, start.Add(time.Hour-time.Millisecond).Equal(k.EndTime.Time()))
	assert.Equal(t, num("47627"), k.Open)
	assert.Equal(t, num("47958"), k.Close)
	assert.True(t, k.Closed)

	_, err = ex.QueryKLines(context.Background(), "BTCUSD", types.Interval3m, types.KLineQueryOptions{})
	assert.Error(t, err, "3m is not a resolution of the charts api")
}

func TestQueryDepth(t *testing.T) {
	ex, _ := newTestExchange(t)

	book, _, err := ex.QueryDepth(context.Background(), "BTCUSD")
	require.NoError(t, err)

	// sorted here: the api sends the bids ascending
	assert.Equal(t, types.PriceVolume{Price: num("47932"), Volume: num("0.6159")}, book.Bids[0])
	assert.Equal(t, num("47930"), book.Bids[2].Price)
	assert.Equal(t, num("47933"), book.Asks[0].Price)

	bid, _ := book.BestBid()
	ask, _ := book.BestAsk()
	assert.True(t, bid.Price.Compare(ask.Price) < 0)
}

func TestQueryAccount(t *testing.T) {
	ex, _ := newTestExchange(t)

	account, err := ex.QueryAccount(context.Background())
	require.NoError(t, err)
	assert.Equal(t, types.AccountTypeFutures, account.AccountType)
	assert.Equal(t, num("34122.66"), account.FuturesInfo.TotalMarginBalance)
	assert.Equal(t, num("34995.52"), account.FuturesInfo.TotalWalletBalance)
	assert.Equal(t, num("34122.66"), account.FuturesInfo.AvailableBalance)

	balances := account.Balances()
	require.Contains(t, balances, "BTC", "XBT is BTC")
	assert.Equal(t, num("0.1185308247").Round(8, fixedpoint.Down), balances["BTC"].Available.Round(8, fixedpoint.Down))
	assert.Equal(t, num("5000"), balances["USD"].Available)
	assert.True(t, balances["USD"].Locked.IsZero())
}

func TestQueryOpenOrders(t *testing.T) {
	ex, _ := newTestExchange(t)

	orders, err := ex.QueryOpenOrders(context.Background(), "BTCUSD")
	require.NoError(t, err)
	require.NotEmpty(t, orders)

	for i := 1; i < len(orders); i++ {
		assert.False(t, orders[i].CreationTime.Before(orders[i-1].CreationTime.Time()), "oldest first")
	}

	var sell *types.Order
	for i := range orders {
		if orders[i].UUID == "59302619-41d2-4f0b-941f-7e7914760ad3" {
			sell = &orders[i]
		}
	}
	require.NotNil(t, sell)
	assert.Equal(t, "BTCUSD", sell.Symbol)
	assert.Equal(t, types.SideTypeSell, sell.Side)
	assert.Equal(t, types.OrderTypeLimit, sell.Type)
	assert.Equal(t, num("10640"), sell.Price)
	assert.Equal(t, num("304"), sell.Quantity)
	assert.Equal(t, types.OrderStatusNew, sell.Status)
	assert.True(t, sell.ReduceOnly)
	assert.True(t, sell.IsFutures)
	assert.Equal(t, hashStringID(sell.UUID), sell.OrderID)
}

func TestSubmitOrder(t *testing.T) {
	ctx := context.Background()
	ex, m := newTestExchange(t)

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market := markets["BTCUSD"]

	cases := []struct {
		name  string
		order types.SubmitOrder
		want  url.Values
	}{
		{
			name:  "limit",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeBuy, Type: types.OrderTypeLimit, Quantity: num("0.00123"), Price: num("24000.4")},
			want:  url.Values{"orderType": {"lmt"}, "symbol": {"PF_XBTUSD"}, "side": {"buy"}, "size": {"0.0012"}, "limitPrice": {"24000"}},
		},
		{
			name:  "limit maker",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeBuy, Type: types.OrderTypeLimitMaker, Quantity: num("0.001"), Price: num("24000"), ClientOrderID: "bbgo-1"},
			want:  url.Values{"orderType": {"post"}, "symbol": {"PF_XBTUSD"}, "side": {"buy"}, "size": {"0.0010"}, "limitPrice": {"24000"}, "cliOrdId": {"bbgo-1"}},
		},
		{
			name:  "limit ioc reduce only",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeSell, Type: types.OrderTypeLimit, TimeInForce: types.TimeInForceIOC, Quantity: num("0.001"), Price: num("50000"), ReduceOnly: true},
			want:  url.Values{"orderType": {"ioc"}, "symbol": {"PF_XBTUSD"}, "side": {"sell"}, "size": {"0.0010"}, "limitPrice": {"50000"}, "reduceOnly": {"true"}},
		},
		{
			name:  "limit fok",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeBuy, Type: types.OrderTypeLimit, TimeInForce: types.TimeInForceFOK, Quantity: num("0.001"), Price: num("24000")},
			want:  url.Values{"orderType": {"fok"}, "symbol": {"PF_XBTUSD"}, "side": {"buy"}, "size": {"0.0010"}, "limitPrice": {"24000"}},
		},
		{
			name:  "market",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeBuy, Type: types.OrderTypeMarket, Quantity: num("0.001")},
			want:  url.Values{"orderType": {"mkt"}, "symbol": {"PF_XBTUSD"}, "side": {"buy"}, "size": {"0.0010"}},
		},
		{
			name:  "stop limit",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeSell, Type: types.OrderTypeStopLimit, Quantity: num("0.001"), StopPrice: num("40000"), Price: num("39900")},
			want:  url.Values{"orderType": {"stp"}, "symbol": {"PF_XBTUSD"}, "side": {"sell"}, "size": {"0.0010"}, "stopPrice": {"40000"}, "limitPrice": {"39900"}},
		},
		{
			name:  "stop market close position",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeSell, Type: types.OrderTypeStopMarket, Quantity: num("0.001"), StopPrice: num("40000"), ClosePosition: true},
			want:  url.Values{"orderType": {"stp"}, "symbol": {"PF_XBTUSD"}, "side": {"sell"}, "size": {"0.0010"}, "stopPrice": {"40000"}, "reduceOnly": {"true"}},
		},
		{
			name:  "take profit market",
			order: types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeSell, Type: types.OrderTypeTakeProfitMarket, Quantity: num("0.001"), StopPrice: num("60000")},
			want:  url.Values{"orderType": {"take_profit"}, "symbol": {"PF_XBTUSD"}, "side": {"sell"}, "size": {"0.0010"}, "stopPrice": {"60000"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			created, err := ex.SubmitOrder(ctx, tc.order)
			require.NoError(t, err)
			assert.Equal(t, tc.want, m.body("/derivatives/api/v3/sendorder"))

			assert.Equal(t, "179f9af8-e45e-469d-b3e9-2fd4675cb7d0", created.UUID)
			assert.Equal(t, hashStringID(created.UUID), created.OrderID)
			assert.Equal(t, types.OrderStatusNew, created.Status)
			assert.True(t, created.IsFutures)
		})
	}

	t.Run("rejected", func(t *testing.T) {
		m.handle(http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder_rejected.json")
		defer m.handle(http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder.json")

		_, err := ex.SubmitOrder(ctx, cases[1].order)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "order rejected")
	})

	t.Run("invalid", func(t *testing.T) {
		_, err := ex.SubmitOrder(ctx, types.SubmitOrder{Symbol: "BTCUSD", Side: types.SideTypeBuy, Type: types.OrderTypeLimit, Quantity: fixedpoint.Zero})
		assert.Error(t, err)

		_, err = ex.SubmitOrder(ctx, types.SubmitOrder{Symbol: "DOGEUSDT", Side: types.SideTypeBuy, Type: types.OrderTypeLimit, Quantity: num("1")})
		assert.Error(t, err)

		long := types.SubmitOrder{Symbol: "BTCUSD", Side: types.SideTypeBuy, Type: types.OrderTypeMarket, Quantity: num("1")}
		for i := 0; i < 101; i++ {
			long.ClientOrderID += "x"
		}
		_, err = ex.SubmitOrder(ctx, long)
		assert.Error(t, err)
	})
}

func TestCancelOrders(t *testing.T) {
	ex, m := newTestExchange(t)
	ctx := context.Background()

	require.NoError(t, ex.CancelOrders(ctx, types.Order{UUID: "cb4e34f6-4eb3-4d4b-9724-4c3035b99d47"}))
	assert.Equal(t, url.Values{"order_id": {"cb4e34f6-4eb3-4d4b-9724-4c3035b99d47"}}, m.body("/derivatives/api/v3/cancelorder"))

	require.NoError(t, ex.CancelOrders(ctx, types.Order{SubmitOrder: types.SubmitOrder{ClientOrderID: "bbgo-1"}}))
	assert.Equal(t, url.Values{"cliOrdId": {"bbgo-1"}}, m.body("/derivatives/api/v3/cancelorder"))

	assert.Error(t, ex.CancelOrders(ctx, types.Order{}))
}

func TestQueryOrder(t *testing.T) {
	ex, m := newTestExchange(t)

	order, err := ex.QueryOrder(context.Background(), types.OrderQuery{Symbol: "BTCUSD", ClientOrderID: "bbgo-test-1"})
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cliOrdIds": {"bbgo-test-1"}}, m.body("/derivatives/api/v3/orders/status"))

	assert.Equal(t, "2ce038ae-c144-4de7-a0f1-82f7f4fca864", order.UUID)
	assert.Equal(t, "BTCUSD", order.Symbol)
	assert.Equal(t, types.OrderStatusPartiallyFilled, order.Status)
	assert.Equal(t, num("0.0004"), order.ExecutedQuantity)
	assert.True(t, order.IsWorking)

	_, err = ex.QueryOrder(context.Background(), types.OrderQuery{OrderUUID: "2ce038ae-c144-4de7-a0f1-82f7f4fca864"})
	require.NoError(t, err)
	assert.Equal(t, url.Values{"orderIds": {"2ce038ae-c144-4de7-a0f1-82f7f4fca864"}}, m.body("/derivatives/api/v3/orders/status"))

	_, err = ex.QueryOrder(context.Background(), types.OrderQuery{Symbol: "BTCUSD"})
	assert.Error(t, err)
}

func TestQueryTrades(t *testing.T) {
	ex, m := newTestExchange(t)

	start := time.UnixMilli(1797189000000)
	trades, err := ex.QueryTrades(context.Background(), "BTCUSD", &types.TradeQueryOptions{StartTime: &start})
	require.NoError(t, err)

	q := m.query("/api/history/v3/executions")
	assert.Equal(t, "PF_XBTUSD", q.Get("tradeable"))
	assert.Equal(t, "1797189000000", q.Get("since"))
	assert.Equal(t, "asc", q.Get("sort"))
	assert.Equal(t, "1000", q.Get("count"))

	require.Len(t, trades, 1)
	tr := trades[0]
	assert.Equal(t, hashStringID("0e7d4a35-0c7b-4fc4-9b5e-6b0f3e3a9c11"), tr.ID)
	assert.Equal(t, "2ce038ae-c144-4de7-a0f1-82f7f4fca864", tr.OrderUUID)
	assert.Equal(t, "BTCUSD", tr.Symbol)
	assert.Equal(t, types.SideTypeBuy, tr.Side)
	assert.True(t, tr.IsBuyer)
	assert.False(t, tr.IsMaker)
	assert.Equal(t, num("47950"), tr.Price)
	assert.Equal(t, num("0.001"), tr.Quantity)
	assert.Equal(t, num("47.95"), tr.QuoteQuantity)
	assert.Equal(t, num("0.023975"), tr.Fee)
	assert.Equal(t, "USD", tr.FeeCurrency)
	assert.True(t, tr.IsFutures)
}

func TestQueryClosedOrders(t *testing.T) {
	ex, m := newTestExchange(t)

	since := time.UnixMilli(1797189000000)
	orders, err := ex.QueryClosedOrders(context.Background(), "BTCUSD", since, time.Time{}, 0)
	require.NoError(t, err)

	q := m.query("/api/history/v3/orders")
	assert.Equal(t, "PF_XBTUSD", q.Get("tradeable"))
	assert.Equal(t, "1797189000000", q.Get("since"))

	// the placement is not a close; the cancellation is
	require.Len(t, orders, 1)
	o := orders[0]
	assert.Equal(t, "5b3ce8a3-3a39-4c0a-9a74-6c4c8f2d0b21", o.UUID)
	assert.Equal(t, types.OrderStatusCanceled, o.Status)
	assert.Equal(t, types.OrderTypeLimitMaker, o.Type)
	assert.Equal(t, "bbgo-test-3", o.ClientOrderID)
	assert.False(t, o.IsWorking)
}

func TestQueryPositionRisk(t *testing.T) {
	ex, _ := newTestExchange(t)

	risks, err := ex.QueryPositionRisk(context.Background())
	require.NoError(t, err)

	// PF_DEFIUSD is not in the instruments fixture, FF_ is not a market
	require.Len(t, risks, 1)
	r := risks[0]
	assert.Equal(t, "BTCUSD", r.Symbol)
	assert.Equal(t, types.PositionShort, r.PositionSide)
	assert.Equal(t, num("-10000"), r.PositionAmount, "negative for a short")
	assert.True(t, r.MarkPrice.Sign() > 0)
	assert.Equal(t, r.MarkPrice.Mul(num("10000")), r.Notional)
}

func TestHasNextPage(t *testing.T) {
	assert.True(t, hasNextPage("b", "a", historyPageSize))
	assert.False(t, hasNextPage("", "a", historyPageSize), "no token")
	assert.False(t, hasNextPage("a", "a", historyPageSize), "the same token")
	assert.False(t, hasNextPage("b", "a", historyPageSize-1), "a short page is the last")
}

func TestToLocalResolution(t *testing.T) {
	for interval := range SupportedIntervals {
		_, err := toLocalResolution(interval)
		assert.NoError(t, err, interval)
	}

	_, err := toLocalResolution(types.Interval3m)
	assert.Error(t, err)
}

func TestToGlobalOrderStatus(t *testing.T) {
	cases := []struct {
		status  string
		filled  string
		want    types.OrderStatus
		working bool
	}{
		{"ENTERED_BOOK", "0", types.OrderStatusNew, true},
		{"ENTERED_BOOK", "0.1", types.OrderStatusPartiallyFilled, true},
		{"TRIGGER_PLACED", "0", types.OrderStatusNew, true},
		{"FULLY_EXECUTED", "1", types.OrderStatusFilled, false},
		{"CANCELLED", "0", types.OrderStatusCanceled, false},
		{"REJECTED", "0", types.OrderStatusRejected, false},
		{"TRIGGER_ACTIVATION_FAILURE", "0", types.OrderStatusRejected, false},
	}

	for _, tc := range cases {
		status, working := toGlobalOrderStatus(tc.status, num(tc.filled))
		assert.Equal(t, tc.want, status, tc.status)
		assert.Equal(t, tc.working, working, tc.status)
	}
}
