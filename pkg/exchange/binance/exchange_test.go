package binance

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/adshao/go-binance/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/testutil"
	"github.com/c9s/bbgo/pkg/types"
)

func Test_newClientOrderID(t *testing.T) {
	cID := newSpotClientOrderID("")
	assert.Len(t, cID, 32)
	strings.HasPrefix(cID, "x-"+spotBrokerID)

	cID = newSpotClientOrderID("myid1")
	assert.Equal(t, "myid1", cID)
}

func Test_new(t *testing.T) {
	ex := New("", "")
	assert.NotEmpty(t, ex)
}

// tickerStatsJSON is a trimmed /ticker/24hr response for a single symbol.
// Binance returns an object rather than a list when one symbol is requested.
const tickerStatsJSON = `{
	"symbol": "BTCUSDT",
	"lastPrice": "44814.42",
	"bidPrice": "44814.41",
	"askPrice": "44814.43",
	"openPrice": "45163.95",
	"highPrice": "46493.32",
	"lowPrice": "44343.18",
	"volume": "1234.5",
	"closeTime": 1766046039011
}`

// The ticker tests build the Exchange directly instead of through New(): the
// server time goroutine that New() starts reads the HTTP client, so swapping the
// transport afterwards would be a data race.
func TestExchange_QueryTicker(t *testing.T) {
	t.Run("spot", func(t *testing.T) {
		transport := &httptesting.MockTransport{}
		client := binance.NewClient("", "")
		client.HTTPClient = &http.Client{Transport: transport}
		transport.GET("/api/v3/ticker/24hr", func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "BTCUSDT", req.URL.Query().Get("symbol"))
			return httptesting.BuildResponseString(http.StatusOK, tickerStatsJSON), nil
		})

		ex := &Exchange{client: client}
		ticker, err := ex.QueryTicker(context.Background(), "btcusdt")
		require.NoError(t, err)
		assert.Equal(t, "44814.42", ticker.Last.String())
		assert.Equal(t, "44814.41", ticker.Buy.String())
		assert.Equal(t, "44814.43", ticker.Sell.String())
		assert.Equal(t, "45163.95", ticker.Open.String())
		assert.Equal(t, "46493.32", ticker.High.String())
		assert.Equal(t, "44343.18", ticker.Low.String())
		assert.Equal(t, "1234.5", ticker.Volume.String())
		assert.Equal(t, int64(1766046039011), ticker.Time.UnixMilli())
	})

	t.Run("futures", func(t *testing.T) {
		transport := &httptesting.MockTransport{}
		client := binance.NewFuturesClient("", "")
		client.HTTPClient = &http.Client{Transport: transport}
		transport.GET("/fapi/v1/ticker/24hr", func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "BTCUSDT", req.URL.Query().Get("symbol"))
			return httptesting.BuildResponseString(http.StatusOK, tickerStatsJSON), nil
		})

		ex := &Exchange{futuresClient: client}
		ex.IsFutures = true
		ticker, err := ex.QueryTicker(context.Background(), "btcusdt")
		require.NoError(t, err)
		assert.Equal(t, "44814.42", ticker.Last.String())
		// the futures ticker has no book prices, so both sides are the last price
		assert.Equal(t, "44814.42", ticker.Buy.String())
		assert.Equal(t, "44814.42", ticker.Sell.String())
	})

	t.Run("error", func(t *testing.T) {
		transport := &httptesting.MockTransport{}
		client := binance.NewClient("", "")
		client.HTTPClient = &http.Client{Transport: transport}
		transport.GET("/api/v3/ticker/24hr", func(req *http.Request) (*http.Response, error) {
			return httptesting.BuildResponseString(http.StatusBadRequest, `{"code":-1121,"msg":"Invalid symbol."}`), nil
		})

		ex := &Exchange{client: client}
		ticker, err := ex.QueryTicker(context.Background(), "nosuch")
		assert.Nil(t, ticker)
		assert.ErrorContains(t, err, "Invalid symbol")
	})
}

func Test_QueryPositionRisk(t *testing.T) {
	key, secret, ok := testutil.IntegrationTestConfigured(t, "BINANCE")
	if !ok {
		t.SkipNow()
		return
	}

	ex := New(key, secret)
	ex.UseFutures()

	assert.NotEmpty(t, ex)
	ctx := context.Background()

	// Test case 1: Query all positions
	positions, err := ex.QueryPositionRisk(ctx)
	assert.NoError(t, err)

	// Test case 2: Query specific symbol position
	positions, err = ex.QueryPositionRisk(ctx, "BTCUSDT")
	assert.NoError(t, err)
	if len(positions) > 0 {
		assert.Equal(t, "BTCUSDT", positions[0].Symbol)
	}

	// Test case 3: Query multiple symbols
	positions, err = ex.QueryPositionRisk(ctx, "BTCUSDT", "ETHUSDT")
	assert.NoError(t, err)
	if len(positions) > 0 {
		symbols := make(map[string]bool)
		for _, pos := range positions {
			symbols[pos.Symbol] = true
		}
		assert.True(t, symbols["BTCUSDT"] || symbols["ETHUSDT"])
	}

}

// futuresKLinesJSON is a /fapi/v1/markPriceKlines (and indexPriceKlines)
// response: one array per kline, with the volume columns zeroed.
const futuresKLinesJSON = `[
	[1766044800000, "44900.10", "45010.00", "44850.00", "44980.50", "0", 1766048399999, "0", 60, "0", "0", "0"],
	[1766048400000, "44980.50", "45100.00", "44900.00", "45050.25", "0", 1766051999999, "0", 60, "0", "0", "0"]
]`

func newMockFuturesRestClient(t *testing.T, path string, check func(q url.Values)) *binanceapi.FuturesRestClient {
	transport := &httptesting.MockTransport{}
	transport.GET(path, func(req *http.Request) (*http.Response, error) {
		check(req.URL.Query())
		return httptesting.BuildResponseString(http.StatusOK, futuresKLinesJSON), nil
	})

	client := binanceapi.NewFuturesRestClient("https://fapi.binance.test")
	client.HttpClient = &http.Client{Transport: transport}
	return client
}

func assertFuturesKLines(t *testing.T, klines []binanceapi.FuturesKLine) {
	require.Len(t, klines, 2)
	assert.Equal(t, int64(1766044800000), klines[0].OpenTime.Time().UnixMilli())
	assert.Equal(t, int64(1766048399999), klines[0].CloseTime.Time().UnixMilli())
	assert.Equal(t, "44900.1", klines[0].Open.String())
	assert.Equal(t, "45010", klines[0].High.String())
	assert.Equal(t, "44850", klines[0].Low.String())
	assert.Equal(t, "44980.5", klines[0].Close.String())
	assert.Equal(t, "45050.25", klines[1].Close.String())
}

func Test_QueryFuturesMarkPriceKLines(t *testing.T) {
	client := newMockFuturesRestClient(t, "/fapi/v1/markPriceKlines", func(q url.Values) {
		assert.Equal(t, "BTCUSDT", q.Get("symbol"))
		assert.Equal(t, "1h", q.Get("interval"))
		assert.Equal(t, "10", q.Get("limit"))
	})

	klines, err := client.NewFuturesMarkPriceKlinesRequest().
		Symbol("BTCUSDT").
		Interval(types.Interval1h).
		Limit(10).
		Do(context.Background())
	require.NoError(t, err)
	assertFuturesKLines(t, klines)
}

func Test_QueryFuturesIndexPriceKLines(t *testing.T) {
	client := newMockFuturesRestClient(t, "/fapi/v1/indexPriceKlines", func(q url.Values) {
		assert.Equal(t, "BTCUSDT", q.Get("pair"))
		assert.Equal(t, "1h", q.Get("interval"))
		assert.Equal(t, "10", q.Get("limit"))
	})

	klines, err := client.NewFuturesIndexPriceKlinesRequest().
		Pair("BTCUSDT").
		Interval(types.Interval1h).
		Limit(10).
		Do(context.Background())
	require.NoError(t, err)
	assertFuturesKLines(t, klines)
}
