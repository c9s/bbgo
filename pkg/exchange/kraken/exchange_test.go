package kraken

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

// testSecret is the example key of the Kraken authentication guide, not a real credential.
const testSecret = "kQH5HW/8p1uGOVjbgWA7FunAmGO8lsSUXNsu3eow76sz84Q18fWxnyRzBHCd3pd5nE9qa99HAZtuZuj6F1huXg==" // pragma: allowlist secret

func readTestdata(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(data)
}

func num(s string) fixedpoint.Value {
	return fixedpoint.MustNewFromString(s)
}

// mockServer answers the Kraken endpoints with the testdata fixtures and records the bodies of
// the private requests.
type mockServer struct {
	t *testing.T

	mu     sync.Mutex
	bodies map[string][]map[string]interface{}
}

func (m *mockServer) body(path string) map[string]interface{} {
	m.mu.Lock()
	defer m.mu.Unlock()

	bodies := m.bodies[path]
	require.NotEmpty(m.t, bodies, "no request to %s", path)
	return bodies[len(bodies)-1]
}

func newTestExchange(t *testing.T) (*Exchange, *mockServer) {
	t.Helper()

	ex, err := New("my-key", testSecret)
	require.NoError(t, err)

	m := &mockServer{t: t, bodies: map[string][]map[string]interface{}{}}

	byVersion := func(v1, internal string) httptesting.RoundTripFunc {
		return func(req *http.Request) (*http.Response, error) {
			fixture := internal
			if req.URL.Query().Get("assetVersion") == "1" {
				fixture = v1
			}

			return httptesting.BuildResponseString(http.StatusOK, readTestdata(t, fixture)), nil
		}
	}

	fixture := func(name string) httptesting.RoundTripFunc {
		return func(req *http.Request) (*http.Response, error) {
			return httptesting.BuildResponseString(http.StatusOK, readTestdata(t, name)), nil
		}
	}

	private := func(name string) httptesting.RoundTripFunc {
		return func(req *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(req.Body)

			var body map[string]interface{}
			require.NoError(t, json.Unmarshal(raw, &body))

			m.mu.Lock()
			m.bodies[req.URL.Path] = append(m.bodies[req.URL.Path], body)
			m.mu.Unlock()

			return httptesting.BuildResponseString(http.StatusOK, readTestdata(t, name)), nil
		}
	}

	transport := &httptesting.MockTransport{}
	transport.GET("/0/public/AssetPairs", byVersion("asset_pairs_v1.json", "asset_pairs.json"))
	transport.GET("/0/public/Assets", byVersion("assets_v1.json", "assets.json"))
	transport.GET("/0/public/Ticker", fixture("ticker_v1.json"))
	transport.GET("/0/public/OHLC", fixture("ohlc.json"))
	transport.POST("/0/private/BalanceEx", private("balance_ex.json"))
	transport.POST("/0/private/AddOrder", private("add_order.json"))
	transport.POST("/0/private/OpenOrders", private("open_orders.json"))
	transport.POST("/0/private/ClosedOrders", private("closed_orders.json"))
	transport.POST("/0/private/TradesHistory", private("trades_history.json"))
	ex.client.HttpClient.Transport = transport

	return ex, m
}

// preloadSymbols fills the symbol registry from the fixtures, without going through the
// public endpoints, whose rate limiters would add a second to every test.
func preloadSymbols(t *testing.T, ex *Exchange) {
	t.Helper()

	decode := func(name string, v interface{}) {
		var resp krakenapi.APIResponse
		require.NoError(t, json.Unmarshal([]byte(readTestdata(t, name)), &resp))
		require.NoError(t, json.Unmarshal(resp.Result, v))
	}

	var displayPairs, internalPairs krakenapi.AssetPairMap
	var displayAssets, internalAssets krakenapi.AssetMap
	decode("asset_pairs_v1.json", &displayPairs)
	decode("asset_pairs.json", &internalPairs)
	decode("assets_v1.json", &displayAssets)
	decode("assets.json", &internalAssets)

	ex.symbols.update(displayPairs, internalPairs, displayAssets, internalAssets)
}

func TestSymbolRegistry(t *testing.T) {
	ex, _ := newTestExchange(t)
	preloadSymbols(t, ex)
	assert.True(t, ex.symbols.loaded())

	names, err := ex.symbols.lookup("BTCUSD")
	require.NoError(t, err)
	assert.Equal(t, pairNames{
		Symbol:   "BTCUSD",
		Display:  "BTC/USD",
		AltName:  "XBTUSD",
		Internal: "XXBTZUSD",
		Base:     "BTC",
		Quote:    "USD",
	}, names)

	// every naming resolves to the same symbol
	for _, name := range []string{"BTC/USD", "XBTUSD", "XXBTZUSD", "XBT/USD"} {
		symbol, err := ex.symbols.toGlobalSymbol(name)
		require.NoError(t, err, name)
		assert.Equal(t, "BTCUSD", symbol, name)
	}

	// ETHUSDT is its own internal name, without the X/Z prefixes
	names, err = ex.symbols.lookup("ETHUSDT")
	require.NoError(t, err)
	assert.Equal(t, "ETHUSDT", names.Internal)
	assert.Equal(t, "ETH/USDT", names.Display)

	_, err = ex.symbols.lookup("XBTUSD")
	assert.Error(t, err, "the bbgo symbol uses the display names")

	_, err = ex.symbols.toGlobalSymbol("DOGEUSD")
	assert.Error(t, err)

	assert.Equal(t, "BTC", ex.symbols.toGlobalCurrency("XXBT"))
	assert.Equal(t, "BTC", ex.symbols.toGlobalCurrency("XBT"))
	assert.Equal(t, "BTC", ex.symbols.toGlobalCurrency("BTC"))
	assert.Equal(t, "USD", ex.symbols.toGlobalCurrency("ZUSD"))
	assert.Equal(t, "ETH", ex.symbols.toGlobalCurrency("XETH"))
	assert.Equal(t, "USDT", ex.symbols.toGlobalCurrency("USDT"))
	assert.Equal(t, "KFEE", ex.symbols.toGlobalCurrency("KFEE"), "unknown assets are kept")
}

func TestSymbolRegistry_NanoIsXNO(t *testing.T) {
	pair := func(wsName, base, quote string) krakenapi.AssetPair {
		return krakenapi.AssetPair{
			AltName:         strings.ReplaceAll(wsName, "/", ""),
			WSName:          wsName,
			AssetClassBase:  "currency",
			Base:            base,
			AssetClassQuote: "currency",
			Quote:           quote,
		}
	}

	displayPairs := krakenapi.AssetPairMap{
		"NANO/USD": pair("NANO/USD", "NANO", "USD"),
		"NANO/BTC": pair("NANO/XBT", "NANO", "BTC"),
	}
	internalPairs := krakenapi.AssetPairMap{
		"NANOUSD": pair("NANO/USD", "NANO", "ZUSD"),
		"NANOXBT": pair("NANO/XBT", "NANO", "XXBT"),
	}
	displayAssets := krakenapi.AssetMap{
		"NANO": {AssetClass: "currency", AltName: "NANO"},
		"USD":  {AssetClass: "currency", AltName: "USD"},
		"BTC":  {AssetClass: "currency", AltName: "XBT"},
	}
	internalAssets := krakenapi.AssetMap{
		"NANO": {AssetClass: "currency", AltName: "NANO"},
		"ZUSD": {AssetClass: "currency", AltName: "USD"},
		"XXBT": {AssetClass: "currency", AltName: "XBT"},
	}

	r := newSymbolRegistry()
	r.update(displayPairs, internalPairs, displayAssets, internalAssets)

	names, err := r.lookup("XNOUSD")
	require.NoError(t, err)
	assert.Equal(t, pairNames{
		Symbol:   "XNOUSD",
		Display:  "NANO/USD",
		AltName:  "NANOUSD",
		Internal: "NANOUSD",
		Base:     "XNO",
		Quote:    "USD",
	}, names, "the requests keep the Kraken names")

	_, err = r.lookup("NANOUSD")
	assert.Error(t, err)

	for _, name := range []string{"NANO/USD", "NANOUSD"} {
		symbol, err := r.toGlobalSymbol(name)
		require.NoError(t, err, name)
		assert.Equal(t, "XNOUSD", symbol, name)
	}

	for _, name := range []string{"NANO/BTC", "NANOXBT", "NANO/XBT"} {
		symbol, err := r.toGlobalSymbol(name)
		require.NoError(t, err, name)
		assert.Equal(t, "XNOBTC", symbol, name)
	}

	assert.Equal(t, "XNO", r.toGlobalCurrency("NANO"))
	assert.Equal(t, "BTC", r.toGlobalCurrency("XXBT"))

	balances := toGlobalBalances(r, krakenapi.ExtendedBalanceMap{
		"NANO": {Balance: num("12.5"), HoldTrade: num("2.5")},
	})
	require.Contains(t, balances, "XNO")
	assert.Equal(t, num("10"), balances["XNO"].Available)
	assert.Equal(t, num("2.5"), balances["XNO"].Locked)
}

func TestExchange_QueryMarkets(t *testing.T) {
	ex, _ := newTestExchange(t)

	markets, err := ex.QueryMarkets(context.Background())
	require.NoError(t, err)
	require.Contains(t, markets, "BTCUSD")

	m := markets["BTCUSD"]
	assert.Equal(t, types.ExchangeKraken, m.Exchange)
	assert.Equal(t, "BTC/USD", m.LocalSymbol)
	assert.Equal(t, "BTC", m.BaseCurrency)
	assert.Equal(t, "USD", m.QuoteCurrency)
	assert.Equal(t, 1, m.PricePrecision)
	assert.Equal(t, 8, m.VolumePrecision)
	assert.Equal(t, 5, m.QuotePrecision)
	assert.Equal(t, num("0.1"), m.TickSize)
	assert.Equal(t, num("0.00000001"), m.StepSize)
	assert.Equal(t, num("0.00006"), m.MinQuantity)
	assert.Equal(t, num("0.5"), m.MinNotional)

	require.Contains(t, markets, "ETHUSDT")
	assert.Equal(t, 2, markets["ETHUSDT"].PricePrecision)
}

func TestExchange_QueryTicker(t *testing.T) {
	ex, _ := newTestExchange(t)
	preloadSymbols(t, ex)

	ticker, err := ex.QueryTicker(context.Background(), "BTCUSD")
	require.NoError(t, err)
	assert.Equal(t, num("47889.5"), ticker.Last)
	assert.Equal(t, num("47879"), ticker.Buy)
	assert.Equal(t, num("47887"), ticker.Sell)
	assert.Equal(t, num("47602.7"), ticker.Open)
	assert.Equal(t, num("48700"), ticker.High)
	assert.Equal(t, num("47383.4"), ticker.Low)
	assert.Equal(t, num("2776.29292638"), ticker.Volume)

	tickers, err := ex.QueryTickers(context.Background(), "BTCUSD")
	require.NoError(t, err)
	assert.Contains(t, tickers, "BTCUSD")
}

func TestExchange_QueryKLines(t *testing.T) {
	ex, _ := newTestExchange(t)
	preloadSymbols(t, ex)
	ctx := context.Background()

	klines, err := ex.QueryKLines(ctx, "BTCUSD", types.Interval1h, types.KLineQueryOptions{})
	require.NoError(t, err)
	require.Len(t, klines, 3)

	assert.Equal(t, time.Unix(1797163200, 0).UTC(), klines[0].StartTime.Time())
	assert.Equal(t, time.Unix(1797163200+3600, 0).UTC().Add(-time.Millisecond), klines[0].EndTime.Time())
	assert.Equal(t, num("47659.9"), klines[0].Open)
	assert.Equal(t, num("47738.3"), klines[0].Close)
	assert.Equal(t, uint64(4647), klines[0].NumberOfTrades)
	assert.True(t, klines[0].Closed)
	assert.True(t, klines[1].Closed)
	assert.False(t, klines[2].Closed, "the newest candle is the current one")

	since := time.Unix(1797166800, 0)
	klines, err = ex.QueryKLines(ctx, "BTCUSD", types.Interval1h, types.KLineQueryOptions{StartTime: &since, Limit: 1})
	require.NoError(t, err)
	require.Len(t, klines, 1)
	assert.Equal(t, since.UTC(), klines[0].StartTime.Time())

	klines, err = ex.QueryKLines(ctx, "BTCUSD", types.Interval1h, types.KLineQueryOptions{Limit: 1})
	require.NoError(t, err)
	require.Len(t, klines, 1)
	assert.False(t, klines[0].Closed, "without a start time, the limit keeps the newest candles")

	_, err = ex.QueryKLines(ctx, "BTCUSD", types.Interval3m, types.KLineQueryOptions{})
	assert.Error(t, err)
}

func TestExchange_QueryAccountBalances(t *testing.T) {
	ex, _ := newTestExchange(t)
	preloadSymbols(t, ex)

	balances, err := ex.QueryAccountBalances(context.Background())
	require.NoError(t, err)

	assert.Equal(t, types.Balance{Currency: "BTC", Available: num("3.0934003"), Locked: num("0.375")}, balances["BTC"])
	assert.Equal(t, types.Balance{Currency: "USD", Available: num("17185.45"), Locked: num("8249.76")}, balances["USD"])
	assert.Equal(t, num("1000"), balances["USDT"].Available)

	// XXBT.F is the Kraken Rewards wallet, not a spot balance
	assert.Len(t, balances, 3)
}

func TestExchange_SubmitOrder(t *testing.T) {
	ex, m := newTestExchange(t)
	ctx := context.Background()

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market := markets["BTCUSD"]

	t.Run("limit maker", func(t *testing.T) {
		order, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			ClientOrderID: "bbgo-grid-0001",
			Symbol:        "BTCUSD",
			Side:          types.SideTypeBuy,
			Type:          types.OrderTypeLimitMaker,
			Price:         num("37500.04"),
			Quantity:      num("0.0123456789"),
			Market:        market,
		})
		require.NoError(t, err)

		assert.Equal(t, "OU22CG-KLAF2-FWUDD7", order.UUID)
		assert.Equal(t, hashStringID("OU22CG-KLAF2-FWUDD7"), order.OrderID)
		assert.Equal(t, types.OrderStatusNew, order.Status)
		assert.True(t, order.IsWorking)

		body := m.body("/0/private/AddOrder")
		assert.Equal(t, "XBTUSD", body["pair"], "orders are placed with the alternate name")
		assert.Equal(t, "buy", body["type"])
		assert.Equal(t, "limit", body["ordertype"])
		assert.Equal(t, "37500.0", body["price"])
		assert.Equal(t, "0.01234567", body["volume"])
		assert.Equal(t, "fciq,post", body["oflags"])
		assert.Equal(t, "bbgo-grid-0001", body["cl_ord_id"])
		assert.NotContains(t, body, "timeinforce")
	})

	t.Run("limit ioc", func(t *testing.T) {
		_, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			Symbol: "BTCUSD", Side: types.SideTypeSell, Type: types.OrderTypeLimit,
			Price: num("40000"), Quantity: num("0.01"), TimeInForce: types.TimeInForceIOC, Market: market,
		})
		require.NoError(t, err)

		body := m.body("/0/private/AddOrder")
		assert.Equal(t, "sell", body["type"])
		assert.Equal(t, "IOC", body["timeinforce"])
		assert.Equal(t, "fciq", body["oflags"])
	})

	t.Run("stop limit", func(t *testing.T) {
		_, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			Symbol: "BTCUSD", Side: types.SideTypeSell, Type: types.OrderTypeStopLimit,
			StopPrice: num("35000"), Price: num("34900"), Quantity: num("0.01"), Market: market,
		})
		require.NoError(t, err)

		body := m.body("/0/private/AddOrder")
		assert.Equal(t, "stop-loss-limit", body["ordertype"])
		assert.Equal(t, "35000.0", body["price"], "price is the trigger price")
		assert.Equal(t, "34900.0", body["price2"], "price2 is the limit price")
	})

	t.Run("market", func(t *testing.T) {
		_, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			Symbol: "BTCUSD", Side: types.SideTypeBuy, Type: types.OrderTypeMarket,
			Quantity: num("0.01"), Market: market,
		})
		require.NoError(t, err)

		body := m.body("/0/private/AddOrder")
		assert.Equal(t, "market", body["ordertype"])
		assert.NotContains(t, body, "price")
	})

	t.Run("invalid client order id", func(t *testing.T) {
		_, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			ClientOrderID: "this-client-order-id-is-too-long",
			Symbol:        "BTCUSD", Side: types.SideTypeBuy, Type: types.OrderTypeLimit,
			Price: num("37500"), Quantity: num("0.01"), Market: market,
		})
		assert.ErrorContains(t, err, "invalid client order id")
	})

	t.Run("unknown symbol", func(t *testing.T) {
		_, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			Symbol: "XBTUSD", Side: types.SideTypeBuy, Type: types.OrderTypeLimit,
			Price: num("37500"), Quantity: num("0.01"),
		})
		assert.Error(t, err)
	})
}

func TestExchange_QueryOpenOrders(t *testing.T) {
	ex, _ := newTestExchange(t)
	preloadSymbols(t, ex)

	orders, err := ex.QueryOpenOrders(context.Background(), "BTCUSD")
	require.NoError(t, err)
	require.Len(t, orders, 1, "OpenOrders has no pair filter, the other pairs are filtered out")

	o := orders[0]
	assert.Equal(t, "OQCLML-BW3P3-BUCMWZ", o.UUID)
	assert.Equal(t, hashStringID("OQCLML-BW3P3-BUCMWZ"), o.OrderID)
	assert.Equal(t, "bbgo-1234", o.ClientOrderID)
	assert.Equal(t, "BTCUSD", o.Symbol)
	assert.Equal(t, types.SideTypeBuy, o.Side)
	assert.Equal(t, types.OrderTypeLimitMaker, o.Type, "the post flag makes it a limit maker")
	assert.Equal(t, num("30010"), o.Price)
	assert.Equal(t, num("1.25"), o.Quantity)
	assert.Equal(t, num("0.375"), o.ExecutedQuantity)
	assert.Equal(t, types.OrderStatusPartiallyFilled, o.Status)
	assert.Equal(t, types.TimeInForceGTC, o.TimeInForce)
	assert.True(t, o.IsWorking)

	orders, err = ex.QueryOpenOrders(context.Background(), "ETHUSDT")
	require.NoError(t, err)
	require.Len(t, orders, 1)
	assert.Equal(t, types.OrderStatusNew, orders[0].Status)
}

func TestExchange_QueryClosedOrders(t *testing.T) {
	ex, m := newTestExchange(t)
	preloadSymbols(t, ex)

	since := time.Unix(1688140000, 0)
	orders, err := ex.QueryClosedOrders(context.Background(), "BTCUSD", since, since.Add(48*time.Hour), 0)
	require.NoError(t, err)
	require.Len(t, orders, 1, "the BTCEUR order is filtered out")

	o := orders[0]
	assert.Equal(t, "O37652-RJWRT-IMO74O", o.UUID)
	assert.Equal(t, types.OrderStatusCanceled, o.Status)
	assert.Equal(t, types.OrderTypeStopLimit, o.Type)
	assert.Equal(t, num("23667"), o.StopPrice)
	assert.False(t, o.IsWorking)

	// the range is capped to one window, and start is exclusive
	body := m.body("/0/private/ClosedOrders")
	assert.Equal(t, float64(since.Unix()-1), body["start"], "start is a JSON number")
	assert.Equal(t, float64(since.Add(historyWindow).Unix()), body["end"])
	assert.Equal(t, true, body["with_cursor"])
	assert.Equal(t, "close", body["closetime"], "orders opened before the window are included")

	orders, err = ex.QueryClosedOrders(context.Background(), "BTCEUR", since, since.Add(time.Hour), 0)
	require.NoError(t, err)
	require.Len(t, orders, 1)
	assert.Equal(t, types.OrderStatusFilled, orders[0].Status)
	assert.Equal(t, types.OrderTypeMarket, orders[0].Type)
	assert.Equal(t, num("27830"), orders[0].AveragePrice)
}

func TestExchange_QueryTrades(t *testing.T) {
	ex, m := newTestExchange(t)
	preloadSymbols(t, ex)

	start := time.Unix(1688667700, 0)
	end := time.Unix(1688667800, 0)
	trades, err := ex.QueryTrades(context.Background(), "BTCUSD", &types.TradeQueryOptions{StartTime: &start, EndTime: &end})
	require.NoError(t, err)
	require.Len(t, trades, 2)

	// oldest first
	assert.Equal(t, uint64(93748275), trades[0].ID)
	assert.Equal(t, uint64(93748276), trades[1].ID)

	tr := trades[1]
	assert.Equal(t, "BTCUSD", tr.Symbol)
	assert.Equal(t, "OQCLML-BW3P3-BUCMWZ", tr.OrderUUID)
	assert.Equal(t, hashStringID("OQCLML-BW3P3-BUCMWZ"), tr.OrderID)
	assert.Equal(t, num("30010"), tr.Price)
	assert.Equal(t, num("0.02"), tr.Quantity)
	assert.Equal(t, num("600.2"), tr.QuoteQuantity)
	assert.Equal(t, "USD", tr.FeeCurrency)
	assert.True(t, tr.IsBuyer)
	assert.True(t, tr.IsMaker)
	assert.Equal(t, types.ExchangeKraken, tr.Exchange)

	body := m.body("/0/private/TradesHistory")
	assert.Equal(t, "XBTUSD", body["pair"])
	assert.Equal(t, float64(start.Unix()-1), body["start"])
	assert.Equal(t, float64(end.Unix()), body["end"])

	// the trades outside the range are dropped, and the limit keeps the oldest
	start = time.Unix(1688667780, 0)
	trades, err = ex.QueryTrades(context.Background(), "BTCUSD", &types.TradeQueryOptions{StartTime: &start, EndTime: &end})
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assert.Equal(t, uint64(93748276), trades[0].ID)

	start = time.Unix(1688667700, 0)
	trades, err = ex.QueryTrades(context.Background(), "BTCUSD", &types.TradeQueryOptions{StartTime: &start, EndTime: &end, Limit: 1})
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assert.Equal(t, uint64(93748275), trades[0].ID)
}

func TestExchange_NoCredentials(t *testing.T) {
	ex, err := New("", "")
	require.NoError(t, err)

	_, err = ex.client.NewGetBalanceExRequest().Do(context.Background())
	assert.Error(t, err)

	_, err = New("key", "not base64!")
	assert.Error(t, err)
}

func TestToLocalInterval(t *testing.T) {
	i, err := toLocalInterval(types.Interval4h)
	require.NoError(t, err)
	assert.Equal(t, krakenapi.OHLCInterval4h, i)

	i, err = toLocalInterval(types.Interval1w)
	require.NoError(t, err)
	assert.Equal(t, krakenapi.OHLCInterval1w, i)
}

// TestExchange_PublicIntegration runs the public endpoints against the live API. It needs no
// credentials; run it with TEST_KRAKEN_PUBLIC=1.
func TestExchange_PublicIntegration(t *testing.T) {
	if os.Getenv("TEST_KRAKEN_PUBLIC") != "1" {
		t.Skip("set TEST_KRAKEN_PUBLIC=1 to run the live public api test")
	}

	ex, err := New("", "")
	require.NoError(t, err)
	ctx := context.Background()

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	require.Contains(t, markets, "BTCUSD")
	assert.Equal(t, "BTC/USD", markets["BTCUSD"].LocalSymbol)

	// every spot pair gets its own symbol: no two pairs collide on base + quote
	pairs, err := ex.client.NewGetAssetPairsRequest().AssetVersion(krakenapi.AssetVersionDisplay).Do(ctx)
	require.NoError(t, err)
	spot := 0
	for _, p := range pairs {
		if isSpotCurrencyPair(p) {
			spot++
		}
	}
	assert.Equal(t, spot, len(markets))
	t.Logf("%d markets", len(markets))

	ticker, err := ex.QueryTicker(ctx, "BTCUSD")
	require.NoError(t, err)
	assert.True(t, ticker.Buy.Compare(ticker.Sell) < 0)

	tickers, err := ex.QueryTickers(ctx)
	require.NoError(t, err)
	assert.Greater(t, len(tickers), 100)

	klines, err := ex.QueryKLines(ctx, "BTCUSD", types.Interval1h, types.KLineQueryOptions{Limit: 10})
	require.NoError(t, err)
	assert.Len(t, klines, 10)

	book, _, err := ex.QueryDepth(ctx, "BTCUSD")
	require.NoError(t, err)
	assert.NotEmpty(t, book.Bids)
	assert.NotEmpty(t, book.Asks)
}
