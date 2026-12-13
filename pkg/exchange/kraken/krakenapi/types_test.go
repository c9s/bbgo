package krakenapi

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

// The public fixtures (time, asset pairs, assets, ticker, depth, ohlc) are live captures of the
// public endpoints. The private ones (open/closed orders, trades history, balance ex) follow the
// documented response shape, since they cannot be captured without an account; add_order and
// websockets_token are the examples of the OpenAPI spec.

func readTestdata(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(data)
}

// newMockClient returns an authenticated client whose transport answers the given path with
// the given fixture, and records the request query.
func newMockClient(t *testing.T, method, path, fixture string) (*RestClient, *http.Request) {
	t.Helper()

	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	captured := &http.Request{}
	handler := func(req *http.Request) (*http.Response, error) {
		*captured = *req
		return httptesting.BuildResponseString(http.StatusOK, readTestdata(t, fixture)), nil
	}

	transport := &httptesting.MockTransport{}
	if method == http.MethodGet {
		transport.GET(path, handler)
	} else {
		transport.POST(path, handler)
	}

	c.HttpClient.Transport = transport
	return c, captured
}

func num(s string) fixedpoint.Value {
	return fixedpoint.MustNewFromString(s)
}

func TestGetServerTimeRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/0/public/Time", "time.json")

	st, err := c.NewGetServerTimeRequest().Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(1797171162), st.UnixTime)
}

func TestGetAssetPairsRequest(t *testing.T) {
	t.Run("internal names", func(t *testing.T) {
		c, req := newMockClient(t, http.MethodGet, "/0/public/AssetPairs", "asset_pairs.json")

		pairs, err := c.NewGetAssetPairsRequest().Pair("XBTUSD,ETHUSDT").Do(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "XBTUSD,ETHUSDT", req.URL.Query().Get("pair"))

		require.Contains(t, pairs, "XXBTZUSD")
		btc := pairs["XXBTZUSD"]
		assert.Equal(t, "XBTUSD", btc.AltName)
		assert.Equal(t, "XBT/USD", btc.WSName)
		assert.Equal(t, "XXBT", btc.Base)
		assert.Equal(t, "ZUSD", btc.Quote)
		assert.Equal(t, 1, btc.PairDecimals)
		assert.Equal(t, 8, btc.LotDecimals)
		assert.Equal(t, num("0.00006"), btc.OrderMin)
		assert.Equal(t, num("0.5"), btc.CostMin)
		assert.Equal(t, num("0.1"), btc.TickSize)
		assert.Equal(t, "online", btc.Status)

		// not every internal name is X/Z-prefixed
		require.Contains(t, pairs, "ETHUSDT")
		assert.Equal(t, "XETH", pairs["ETHUSDT"].Base)
	})

	t.Run("display names", func(t *testing.T) {
		c, req := newMockClient(t, http.MethodGet, "/0/public/AssetPairs", "asset_pairs_v1.json")

		pairs, err := c.NewGetAssetPairsRequest().AssetVersion(AssetVersionDisplay).Do(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "1", req.URL.Query().Get("assetVersion"))

		require.Contains(t, pairs, "BTC/USD")
		btc := pairs["BTC/USD"]
		assert.Equal(t, "BTC", btc.Base)
		assert.Equal(t, "USD", btc.Quote)

		// altname and wsname do not change with the asset version
		assert.Equal(t, "XBTUSD", btc.AltName)
		assert.Equal(t, "XBT/USD", btc.WSName)
	})
}

func TestGetAssetsRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/0/public/Assets", "assets.json")
	assets, err := c.NewGetAssetsRequest().Do(context.Background())
	require.NoError(t, err)
	require.Contains(t, assets, "XXBT")
	assert.Equal(t, "XBT", assets["XXBT"].AltName)
	assert.Equal(t, 10, assets["XXBT"].Decimals)
	// documented as a number, sent as a string
	assert.Equal(t, num("0.01"), assets["XXBT"].MarginRate)

	c, _ = newMockClient(t, http.MethodGet, "/0/public/Assets", "assets_v1.json")
	assets, err = c.NewGetAssetsRequest().AssetVersion(AssetVersionDisplay).Do(context.Background())
	require.NoError(t, err)
	require.Contains(t, assets, "BTC")
	assert.Equal(t, "XBT", assets["BTC"].AltName)
}

func TestGetTickerRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/0/public/Ticker", "ticker.json")

	tickers, err := c.NewGetTickerRequest().Do(context.Background())
	require.NoError(t, err)
	require.Contains(t, tickers, "XXBTZUSD")

	ticker := tickers["XXBTZUSD"]
	assert.Equal(t, num("47887.0"), ticker.Ask[0])
	assert.Equal(t, num("47886.9"), ticker.Bid[0])
	assert.Equal(t, num("47889.5"), ticker.LastTradeClosed[0])
	assert.Equal(t, num("2776.29177638"), ticker.Volume[1])
	assert.Equal(t, num("47383.4"), ticker.Low[1])
	assert.Equal(t, num("48700"), ticker.High[1])
	assert.Equal(t, num("47602.7"), ticker.Open)
	assert.Equal(t, int64(108796), ticker.NumberOfTrades[1])
}

func TestGetDepthRequest(t *testing.T) {
	c, req := newMockClient(t, http.MethodGet, "/0/public/Depth", "depth_v1.json")

	depth, err := c.NewGetDepthRequest("BTC/USD").Count(3).AssetVersion(AssetVersionDisplay).Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "BTC/USD", req.URL.Query().Get("pair"))
	assert.Equal(t, "3", req.URL.Query().Get("count"))

	require.Contains(t, depth, "BTC/USD")
	book := depth["BTC/USD"]
	require.Len(t, book.Asks, 3)
	require.Len(t, book.Bids, 3)
	assert.Equal(t, num("47887"), book.Asks[0].Price)
	assert.Equal(t, num("4.051"), book.Asks[0].Volume)
	assert.Equal(t, time.Unix(1797171165, 0).UTC(), book.Asks[0].Timestamp.Time())
	assert.Equal(t, num("47886.9"), book.Bids[0].Price)
}

func TestGetOHLCRequest(t *testing.T) {
	c, req := newMockClient(t, http.MethodGet, "/0/public/OHLC", "ohlc.json")

	since := time.Unix(1797163200, 0)
	result, err := c.NewGetOHLCRequest("XBTUSD").Interval(OHLCInterval1h).Since(since).Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "60", req.URL.Query().Get("interval"))
	assert.Equal(t, "1797163200", req.URL.Query().Get("since"))

	assert.Equal(t, "XXBTZUSD", result.Pair)
	assert.Equal(t, int64(1797166800), result.Last)
	require.Len(t, result.Candles, 3)

	candle := result.Candles[0]
	assert.Equal(t, time.Unix(1797163200, 0).UTC(), candle.Time.Time())
	assert.Equal(t, num("47659.9"), candle.Open)
	assert.Equal(t, num("47751.7"), candle.High)
	assert.Equal(t, num("47493.6"), candle.Low)
	assert.Equal(t, num("47738.3"), candle.Close)
	assert.Equal(t, num("47623.3"), candle.VWAP)
	assert.Equal(t, num("73.12173417"), candle.Volume)
	assert.Equal(t, int64(4647), candle.Count)
}

func TestGetBalanceExRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodPost, "/0/private/BalanceEx", "balance_ex.json")

	balances, err := c.NewGetBalanceExRequest().Do(context.Background())
	require.NoError(t, err)
	require.Contains(t, balances, "XXBT")
	assert.Equal(t, num("3.4684003"), balances["XXBT"].Balance)
	assert.Equal(t, num("0.375"), balances["XXBT"].HoldTrade)
	assert.Contains(t, balances, "XXBT.F")
	assert.Equal(t, num("1.26844502"), balances["USDT"].Credit)
}

func TestGetOpenOrdersRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodPost, "/0/private/OpenOrders", "open_orders.json")

	resp, err := c.NewGetOpenOrdersRequest().Trades(true).Do(context.Background())
	require.NoError(t, err)
	assert.Nil(t, resp.Cursor)

	orders := resp.Open.Orders()
	require.Len(t, orders, 2)

	byID := map[string]Order{}
	for _, o := range orders {
		byID[o.TxID] = o
	}

	o := byID["OQCLML-BW3P3-BUCMWZ"]
	assert.Equal(t, "OQCLML-BW3P3-BUCMWZ", o.TxID)
	assert.Equal(t, "bbgo-1234", o.ClientOrderID)
	require.NotNil(t, o.UserRef)
	assert.Equal(t, int64(0), *o.UserRef)
	assert.Equal(t, OrderStatusOpen, o.Status)
	assert.Equal(t, time.Unix(1688666559, 897400000).UTC(), o.OpenTime.Time())
	assert.True(t, o.ExpireTime.Time().IsZero())
	assert.Equal(t, "XBTUSD", o.Description.Pair)
	assert.Equal(t, SideBuy, o.Description.Side)
	assert.Equal(t, OrderTypeLimit, o.Description.OrderType)
	assert.Equal(t, num("30010"), o.Description.Price)
	assert.Equal(t, "gtc", o.TimeInForce)
	assert.Equal(t, num("1.25"), o.Volume)
	assert.Equal(t, num("0.375"), o.VolumeExecuted)
	assert.Equal(t, "fciq,post", o.OrderFlags)
	assert.Equal(t, []string{"TCCCTY-WE2O6-P3NB37"}, o.Trades)

	assert.Nil(t, byID["OB5VMB-B4U2U-DK2WRW"].UserRef)
}

func TestGetClosedOrdersRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodPost, "/0/private/ClosedOrders", "closed_orders.json")

	resp, err := c.NewGetClosedOrdersRequest().
		Start(1688148000).
		WithCursor(true).
		Do(context.Background())
	require.NoError(t, err)

	byID := map[string]Order{}
	for _, o := range resp.Closed.Orders() {
		byID[o.TxID] = o
	}

	canceled := byID["O37652-RJWRT-IMO74O"]
	assert.Equal(t, OrderStatusCanceled, canceled.Status)
	assert.Equal(t, "User requested", canceled.Reason)
	assert.Equal(t, OrderTypeStopLossLimit, canceled.Description.OrderType)

	filled := byID["O6YDQ5-LOMWU-37YKEE"]
	assert.Equal(t, OrderStatusClosed, filled.Status)
	assert.Equal(t, "", filled.Reason)
	assert.Equal(t, time.Unix(1688148493, 792200000).UTC(), filled.CloseTime.Time())
	assert.Equal(t, num("27830"), filled.Price)
	assert.Equal(t, num("0.07236"), filled.Fee)
}

func TestGetTradesHistoryRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodPost, "/0/private/TradesHistory", "trades_history.json")

	resp, err := c.NewGetTradesHistoryRequest().Limit(100).WithCursor(true).Do(context.Background())
	require.NoError(t, err)

	trades := resp.Trades.Trades()
	require.Len(t, trades, 2)

	byID := map[string]Trade{}
	for _, tr := range trades {
		byID[tr.TxID] = tr
	}

	tr := byID["THVRQM-33VKH-UCI7BS"]
	assert.Equal(t, "OQCLML-BW3P3-BUCMWZ", tr.OrderTxID)
	assert.Equal(t, "XXBTZUSD", tr.Pair)
	assert.Equal(t, SideBuy, tr.Side)
	assert.Equal(t, num("30010"), tr.Price)
	assert.Equal(t, num("600.2"), tr.Cost)
	assert.Equal(t, num("0.02"), tr.Volume)
	assert.Equal(t, uint64(93748276), tr.TradeID)
	assert.True(t, tr.Maker)

	// microsecond precision is kept, it does not go through float64
	assert.Equal(t, time.Unix(1688667796, 880211000).UTC(), tr.Time.Time())
}

func TestGetWebSocketsTokenRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodPost, "/0/private/GetWebSocketsToken", "websockets_token.json")

	token, err := c.NewGetWebSocketsTokenRequest().Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "1Dwc4lzSwNWOAwkMdqhssNNFhs1ed606d1WcF3XfEMw", token.Token)
	assert.Equal(t, int64(900), token.Expires)
}

func TestUnixTime(t *testing.T) {
	cases := map[string]time.Time{
		`1688666559.8974`:   time.Unix(1688666559, 897400000).UTC(),
		`"1688666559.8974"`: time.Unix(1688666559, 897400000).UTC(),
		`1688666559`:        time.Unix(1688666559, 0).UTC(),
		`1688667796.880211`: time.Unix(1688667796, 880211000).UTC(),
		`0`:                 {},
		`null`:              {},
	}

	for in, want := range cases {
		var ut UnixTime
		require.NoError(t, ut.UnmarshalJSON([]byte(in)), in)
		assert.Equal(t, want, ut.Time(), in)
	}

	var ut UnixTime
	assert.Error(t, ut.UnmarshalJSON([]byte(`"abc"`)))
}

func TestQueryTradesRequest(t *testing.T) {
	// QueryTrades answers with the same trade objects as TradesHistory, without the envelope
	// around them.
	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	var captured []byte
	transport := &httptesting.MockTransport{}
	transport.POST("/0/private/QueryTrades", func(req *http.Request) (*http.Response, error) {
		captured, _ = io.ReadAll(req.Body)
		return httptesting.BuildResponseString(http.StatusOK, `{"error":[],"result":{"THVRQM-33VKH-UCI7BS":{"ordertxid":"OQCLML-BW3P3-BUCMWZ","pair":"XXBTZUSD","time":1688667796.8802,"type":"buy","ordertype":"limit","price":"30010.00000","cost":"600.20000","fee":"0.00000","vol":"0.02000000","margin":"0.00000","misc":"","trade_id":93748276,"maker":true}}}`), nil
	})
	c.HttpClient.Transport = transport

	trades, err := c.NewQueryTradesRequest("THVRQM-33VKH-UCI7BS,TCWJEG-FL4SZ-3FKGH6").Do(context.Background())
	require.NoError(t, err)
	assert.Contains(t, string(captured), `"txid":"THVRQM-33VKH-UCI7BS,TCWJEG-FL4SZ-3FKGH6"`)

	list := trades.Trades()
	require.Len(t, list, 1)
	assert.Equal(t, "THVRQM-33VKH-UCI7BS", list[0].TxID)
	assert.Equal(t, uint64(93748276), list[0].TradeID)
}
