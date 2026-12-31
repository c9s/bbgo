package bullish

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/bullish/bullishapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	testAccount = "111000000000002"
	testSymbol  = "BTCUSDC"

	tifGTC           = "GTC"
	quantity001      = "0.01000000"
	fieldCommandType = "commandType"
)

func readTestData(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("bullishapi/testdata/" + name)
	require.NoError(t, err)
	return string(data)
}

func jsonResponse(body string) *http.Response {
	return httptesting.BuildResponseString(http.StatusOK, body)
}

// newMockExchange returns an exchange on a mock transport that answers the login and the
// trading accounts (111000000000002 is the primary account of the fixture).
func newMockExchange(t *testing.T, tradingAccountID string) (*Exchange, *httptesting.MockTransport) {
	t.Helper()

	ex, err := New("key", "secret", tradingAccountID)
	require.NoError(t, err)

	transport := &httptesting.MockTransport{}
	ex.client.HttpClient = &http.Client{Transport: transport}

	transport.GET("/trading-api/v1/users/hmac/login", func(req *http.Request) (*http.Response, error) {
		return jsonResponse(`{"authorizer":"auth","token":"jwt"}`), nil
	})
	transport.GET("/trading-api/v1/accounts/trading-accounts", func(req *http.Request) (*http.Response, error) {
		return jsonResponse(readTestData(t, "trading_accounts.json")), nil
	})
	transport.GET("/trading-api/v1/markets", func(req *http.Request) (*http.Response, error) {
		return jsonResponse(readTestData(t, "markets.json")), nil
	})

	return ex, transport
}

func TestSelectTradingAccount(t *testing.T) {
	var accounts []bullishapi.TradingAccount
	require.NoError(t, json.Unmarshal([]byte(readTestData(t, "trading_accounts.json")), &accounts))

	a, err := selectTradingAccount(accounts, "")
	require.NoError(t, err)
	assert.Equal(t, "111000000000002", a.TradingAccountID, "the primary account")

	a, err = selectTradingAccount(accounts, "111000000000001")
	require.NoError(t, err)
	assert.Equal(t, "111000000000001", a.TradingAccountID, "the configured account")

	_, err = selectTradingAccount(accounts, "999")
	assert.ErrorContains(t, err, "trading account 999 is not accessible")

	accounts[1].IsPrimaryAccount = "false"
	_, err = selectTradingAccount(accounts, "")
	assert.ErrorContains(t, err, "no primary trading account")

	a, err = selectTradingAccount(accounts[:1], "")
	require.NoError(t, err)
	assert.Equal(t, "111000000000001", a.TradingAccountID, "the only account")
}

func TestTradingAccountID_ResolvedOnceWithItsRateLimitToken(t *testing.T) {
	ex, transport := newMockExchange(t, "")

	queried := 0
	transport.GET("/trading-api/v1/accounts/trading-accounts", func(req *http.Request) (*http.Response, error) {
		queried++
		return jsonResponse(readTestData(t, "trading_accounts.json")), nil
	})
	transport.GET("/trading-api/v1/accounts/asset", func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, testAccount, req.URL.Query().Get("tradingAccountId"))
		assert.Equal(t, "token-of-111000000000002", req.Header.Get("BX-RATELIMIT-TOKEN"))
		return jsonResponse(readTestData(t, "asset_accounts.json")), nil
	})

	ctx := context.Background()
	for i := 0; i < 2; i++ {
		balances, err := ex.QueryAccountBalances(ctx)
		require.NoError(t, err)
		assert.Equal(t, fixedpoint.MustNewFromString("0.51"), balances["BTC"].Available)
		assert.Equal(t, fixedpoint.MustNewFromString("0.01"), balances["BTC"].Locked)
		assert.Equal(t, fixedpoint.MustNewFromString("0.52"), balances["BTC"].NetAsset)
		assert.Equal(t, fixedpoint.MustNewFromString("751.8075"), balances["USDC"].Locked)
	}

	assert.Equal(t, 1, queried)

	account, err := ex.QueryAccount(ctx)
	require.NoError(t, err)
	assert.Equal(t, types.AccountTypeSpot, account.AccountType)
	_, ok := account.Balance("USDC")
	assert.True(t, ok)
}

func TestQueryMarkets(t *testing.T) {
	ex, _ := newMockExchange(t, testAccount)

	markets, err := ex.QueryMarkets(context.Background())
	require.NoError(t, err)

	// the perpetual, the dated future and the option are left out
	assert.Len(t, markets, 2)
	btc, ok := markets[testSymbol]
	require.True(t, ok)
	assert.Equal(t, types.ExchangeBullish, btc.Exchange)
	assert.Equal(t, "BTC", btc.BaseCurrency)
	assert.Equal(t, "USDC", btc.QuoteCurrency)
	assert.Equal(t, 4, btc.PricePrecision)
	assert.Equal(t, 8, btc.VolumePrecision)
	assert.Equal(t, fixedpoint.MustNewFromString("0.1"), btc.TickSize)
	assert.Equal(t, fixedpoint.MustNewFromString("0.00000001"), btc.StepSize)
	assert.Equal(t, fixedpoint.MustNewFromString("0.0001"), btc.MinQuantity)
	assert.Equal(t, fixedpoint.MustNewFromString("100"), btc.MaxQuantity)
}

func TestQueryTicker(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)
	transport.GET("/trading-api/v1/markets/BTCUSDC/tick", func(req *http.Request) (*http.Response, error) {
		return jsonResponse(readTestData(t, "tick.json")), nil
	})

	ticker, err := ex.QueryTicker(context.Background(), testSymbol)
	require.NoError(t, err)
	assert.Equal(t, fixedpoint.MustNewFromString("47760.2"), ticker.Buy)
	assert.Equal(t, fixedpoint.MustNewFromString("47760.3"), ticker.Sell)
	assert.Equal(t, fixedpoint.MustNewFromString("50297.019"), ticker.Last)
	assert.Equal(t, fixedpoint.MustNewFromString("15108.35277067"), ticker.Volume)

	tickers, err := ex.QueryTickers(context.Background(), testSymbol)
	require.NoError(t, err)
	assert.Contains(t, tickers, testSymbol)
}

func TestQueryDepth(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)
	transport.GET("/trading-api/v1/markets/BTCUSDC/orderbook/hybrid", func(req *http.Request) (*http.Response, error) {
		return jsonResponse(readTestData(t, "orderbook.json")), nil
	})

	book, seq, err := ex.QueryDepth(context.Background(), testSymbol)
	require.NoError(t, err)
	assert.Equal(t, int64(4234158945), seq)
	require.Len(t, book.Bids, 5)
	assert.Equal(t, fixedpoint.MustNewFromString("50297.1"), book.Bids[0].Price)
	assert.Equal(t, fixedpoint.MustNewFromString("0.00039036"), book.Bids[0].Volume)
}

func TestKLineRange(t *testing.T) {
	now := time.Date(2025, 1, 2, 10, 30, 0, 0, time.UTC)
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2025, 1, 1, 5, 0, 0, 0, time.UTC)

	s, e := klineRange(types.Interval1h, &start, &end, 3, now)
	assert.Equal(t, start, s)
	assert.Equal(t, end, e, "both bounds given")

	s, e = klineRange(types.Interval1h, &start, nil, 3, now)
	assert.Equal(t, start, s)
	assert.Equal(t, start.Add(2*time.Hour), e, "limit klines from the start")

	_, e = klineRange(types.Interval1h, &start, nil, 1000, now)
	assert.Equal(t, now, e, "never past now")

	s, e = klineRange(types.Interval1h, nil, &end, 3, now)
	assert.Equal(t, start.Add(3*time.Hour), s, "limit klines up to the end")
	assert.Equal(t, end, e)

	s, e = klineRange(types.Interval1h, nil, nil, 3, now)
	assert.Equal(t, time.Date(2025, 1, 2, 8, 0, 0, 0, time.UTC), s, "the latest limit klines")
	assert.Equal(t, now, e)
}

// candlePage returns a page of 1h candles opening at the given times, newest first.
func candlePage(starts []time.Time, next string) string {
	type candle struct {
		Open               string `json:"open"`
		High               string `json:"high"`
		Low                string `json:"low"`
		Close              string `json:"close"`
		Volume             string `json:"volume"`
		CreatedAtTimestamp string `json:"createdAtTimestamp"`
	}

	page := struct {
		Data  []candle         `json:"data"`
		Links bullishapi.Links `json:"links"`
	}{}
	for i := len(starts) - 1; i >= 0; i-- {
		page.Data = append(page.Data, candle{"1", "2", "0.5", "1.5", "10", strconv.FormatInt(starts[i].UnixMilli(), 10)})
	}

	if next != "" {
		link := "/trading-api/v1/markets/BTCUSDC/candle?_nextPage=" + next
		page.Links.Next = &link
	}

	b, _ := json.Marshal(page)
	return string(b)
}

func TestQueryKLines_PagesNewestFirst(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	hours := func(from, to int) (out []time.Time) {
		for h := from; h < to; h++ {
			out = append(out, start.Add(time.Duration(h)*time.Hour))
		}
		return out
	}

	transport.GET("/trading-api/v1/markets/BTCUSDC/candle", func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		assert.Equal(t, "1h", q.Get("timeBucket"))
		assert.Equal(t, "2024-12-31T23:59:59.999Z", q.Get("createdAtDatetime[gte]"))
		assert.Equal(t, "2025-01-01T09:00:00.001Z", q.Get("createdAtDatetime[lte]"))

		switch q.Get("_nextPage") {
		case "":
			return jsonResponse(candlePage(hours(5, 10), "p2")), nil
		case "p2":
			return jsonResponse(candlePage(hours(0, 5), "")), nil
		}
		return nil, fmt.Errorf("unexpected page %q", q.Get("_nextPage"))
	})

	end := start.Add(9 * time.Hour)
	klines, err := ex.QueryKLines(context.Background(), testSymbol, types.Interval1h, types.KLineQueryOptions{
		StartTime: &start, EndTime: &end,
	})
	require.NoError(t, err)
	require.Len(t, klines, 10)
	for i, k := range klines {
		assert.Equal(t, start.Add(time.Duration(i)*time.Hour), k.StartTime.Time().UTC(), "oldest first")
		assert.Equal(t, k.StartTime.Time().Add(time.Hour-time.Millisecond), k.EndTime.Time())
		assert.True(t, k.Closed)
		assert.Equal(t, types.ExchangeBullish, k.Exchange)
	}

	klines, err = ex.QueryKLines(context.Background(), testSymbol, types.Interval1h, types.KLineQueryOptions{
		StartTime: &start, EndTime: &end, Limit: 3,
	})
	require.NoError(t, err)
	require.Len(t, klines, 3)
	assert.Equal(t, start.Add(7*time.Hour), klines[0].StartTime.Time().UTC(), "the latest klines of the range")

	_, err = ex.QueryKLines(context.Background(), testSymbol, types.Interval4h, types.KLineQueryOptions{})
	assert.ErrorContains(t, err, "unsupported interval 4h")
}

func TestClientOrderID(t *testing.T) {
	ex, _ := newMockExchange(t, testAccount)

	id, err := ex.clientOrderID("1798190000000001")
	require.NoError(t, err)
	assert.Equal(t, "1798190000000001", id)

	for _, bad := range []string{"abc", "-1", "0123", "+12", "99999999999999999999", "1.5"} {
		_, err := ex.clientOrderID(bad)
		assert.Error(t, err, bad)
	}

	ex.clientOrderIDs.now = func() time.Time { return time.UnixMicro(1798192107867000) }
	a, err := ex.clientOrderID("")
	require.NoError(t, err)
	b, err := ex.clientOrderID(types.NoClientOrderID)
	require.NoError(t, err)
	assert.Equal(t, "1798192107867000", a)
	assert.Equal(t, "1798192107867001", b, "unique within the same microsecond")
}

//nolint:goconst // the expected request bodies spell out the wire field names
func TestSubmitOrder(t *testing.T) {
	market := types.Market{Symbol: testSymbol, PricePrecision: 1, VolumePrecision: 8, TickSize: fixedpoint.MustNewFromString("0.1"), StepSize: fixedpoint.MustNewFromString("0.00000001")}

	for _, tc := range []struct {
		name  string
		order types.SubmitOrder
		want  map[string]any
		err   string
	}{
		{
			name:  "limit",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeBuy, Type: types.OrderTypeLimit, Quantity: fixedpoint.MustNewFromString("0.0123456789"), Price: fixedpoint.MustNewFromString("50000.06"), Market: market, ClientOrderID: "42"},
			want:  map[string]any{"type": "LIMIT", "side": "BUY", "quantity": "0.01234567", "price": "50000.0", "timeInForce": tifGTC, "clientOrderId": "42"},
		},
		{
			name:  "limit maker is post only",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeSell, Type: types.OrderTypeLimitMaker, Quantity: fixedpoint.MustNewFromString("0.01"), Price: fixedpoint.MustNewFromString("52000"), Market: market, ClientOrderID: "43"},
			want:  map[string]any{"type": "POST_ONLY", "side": "SELL", "quantity": quantity001, "price": "52000.0", "timeInForce": tifGTC, "clientOrderId": "43"},
		},
		{
			name:  "market IOC",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeBuy, Type: types.OrderTypeMarket, Quantity: fixedpoint.MustNewFromString("0.01"), TimeInForce: types.TimeInForceIOC, Market: market, ClientOrderID: "44"},
			want:  map[string]any{"type": "MARKET", "side": "BUY", "quantity": quantity001, "timeInForce": "IOC", "clientOrderId": "44"},
		},
		{
			name:  "stop limit",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeSell, Type: types.OrderTypeStopLimit, Quantity: fixedpoint.MustNewFromString("0.01"), Price: fixedpoint.MustNewFromString("48000"), StopPrice: fixedpoint.MustNewFromString("48100"), Market: market, ClientOrderID: "45"},
			want:  map[string]any{"type": "STOP_LIMIT", "side": "SELL", "quantity": quantity001, "price": "48000.0", "stopPrice": "48100.0", "timeInForce": tifGTC, "clientOrderId": "45"},
		},
		{
			name:  "stop market is not supported",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeSell, Type: types.OrderTypeStopMarket, Quantity: fixedpoint.MustNewFromString("0.01"), ClientOrderID: "46"},
			err:   "unsupported order type",
		},
		{
			name:  "a limit order needs a price",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeBuy, Type: types.OrderTypeLimit, Quantity: fixedpoint.MustNewFromString("0.01"), ClientOrderID: "47"},
			err:   "needs a price",
		},
		{
			name:  "a non numeric client order id",
			order: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeBuy, Type: types.OrderTypeMarket, Quantity: fixedpoint.MustNewFromString("0.01"), ClientOrderID: "grid-1"},
			err:   "must be a positive 64-bit integer",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, transport := newMockExchange(t, testAccount)

			transport.POST("/trading-api/v2/orders", func(req *http.Request) (*http.Response, error) {
				var fields map[string]any
				require.NoError(t, json.NewDecoder(req.Body).Decode(&fields))
				want := map[string]any{fieldCommandType: "V3CreateOrder", "tradingAccountId": testAccount, "symbol": testSymbol}
				for k, v := range tc.want {
					want[k] = v
				}
				assert.Equal(t, want, fields)
				assert.NotEmpty(t, req.Header.Get("BX-SIGNATURE"))

				return jsonResponse(fmt.Sprintf(`{"message":"Command acknowledged - CreateOrder","requestId":"1","orderId":"633910775316480001","clientOrderId":%q}`,
					fields["clientOrderId"])), nil
			})

			order, err := ex.SubmitOrder(context.Background(), tc.order)
			if tc.err != "" {
				assert.ErrorContains(t, err, tc.err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, uint64(633910775316480001), order.OrderID)
			assert.Equal(t, "633910775316480001", order.UUID)
			assert.Equal(t, types.OrderStatusNew, order.Status)
			assert.True(t, order.IsWorking)
			assert.Equal(t, tc.want["clientOrderId"], order.ClientOrderID)
			assert.Equal(t, types.ExchangeBullish, order.Exchange)
		})
	}
}

func TestSubmitOrder_GeneratesTheClientOrderID(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)
	ex.clientOrderIDs.now = func() time.Time { return time.UnixMicro(1798192107867000) }

	transport.POST("/trading-api/v2/orders", func(req *http.Request) (*http.Response, error) {
		var fields map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&fields))
		assert.Equal(t, "1798192107867000", fields["clientOrderId"])
		return jsonResponse(`{"message":"ok","requestId":"1","orderId":"633910775316480001"}`), nil
	})

	order, err := ex.SubmitOrder(context.Background(), types.SubmitOrder{
		Symbol: testSymbol, Side: types.SideTypeBuy, Type: types.OrderTypeMarket, Quantity: fixedpoint.MustNewFromString("0.01"),
	})
	require.NoError(t, err)
	assert.Equal(t, "1798192107867000", order.ClientOrderID)
}

func TestQueryOpenOrders_Pages(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	transport.GET("/trading-api/v2/orders", func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		assert.Equal(t, "OPEN", q.Get("status"))
		assert.Equal(t, testSymbol, q.Get("symbol"))
		assert.Equal(t, testAccount, q.Get("tradingAccountId"))
		assert.Equal(t, "true", q.Get("_metaData"))

		if q.Get("_nextPage") == "" {
			return jsonResponse(readTestData(t, "orders_page.json")), nil
		}

		assert.Equal(t, "Mjk3NzM1MzQ5NDI0NjIwMDMy", q.Get("_nextPage"))
		return jsonResponse(`{"data":[],"links":{"next":null,"previous":null}}`), nil
	})

	orders, err := ex.QueryOpenOrders(context.Background(), testSymbol)
	require.NoError(t, err)
	require.Len(t, orders, 2)

	o := orders[0]
	assert.Equal(t, uint64(797735387747975680), o.OrderID)
	assert.Equal(t, "797735387747975680", o.UUID)
	assert.Equal(t, "1798190000000001", o.ClientOrderID)
	assert.Equal(t, types.OrderTypeLimit, o.Type)
	assert.Equal(t, types.OrderStatusPartiallyFilled, o.Status)
	assert.Equal(t, fixedpoint.MustNewFromString("0.005"), o.ExecutedQuantity)
	assert.True(t, o.IsWorking)
	assert.Equal(t, int64(1798191000123), o.CreationTime.Time().UnixMilli())

	assert.Equal(t, types.OrderTypeLimitMaker, orders[1].Type)
	assert.Equal(t, types.OrderStatusCanceled, orders[1].Status)
	assert.False(t, orders[1].IsWorking)
}

//nolint:goconst // the expected request bodies spell out the wire field names
func TestCancelOrders(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	var cancelled []map[string]any
	transport.POST("/trading-api/v2/command", func(req *http.Request) (*http.Response, error) {
		var fields map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&fields))
		cancelled = append(cancelled, fields)
		if fields["orderId"] == "3" {
			return httptesting.BuildResponseString(http.StatusBadRequest,
				`{"errorCode":2003,"errorCodeName":"ORDER_NOT_FOUND","message":"Order not found"}`), nil
		}
		return jsonResponse(`{"message":"Command acknowledged - CancelOrder","requestId":"1","commandType":"V3CancelOrder"}`), nil
	})

	err := ex.CancelOrders(context.Background(),
		types.Order{SubmitOrder: types.SubmitOrder{Symbol: testSymbol}, UUID: "1"},
		types.Order{SubmitOrder: types.SubmitOrder{Symbol: "ETHUSDC", ClientOrderID: "99"}},
		types.Order{SubmitOrder: types.SubmitOrder{Symbol: testSymbol}, OrderID: 3},
		types.Order{SubmitOrder: types.SubmitOrder{Symbol: testSymbol}},
	)
	assert.ErrorContains(t, err, "cancel order 3: bullish api error: status 400, ORDER_NOT_FOUND")
	assert.ErrorContains(t, err, "neither an order id nor a client order id")

	require.Len(t, cancelled, 3)
	assert.Equal(t, map[string]any{fieldCommandType: "V3CancelOrder", "tradingAccountId": testAccount, "symbol": testSymbol, "orderId": "1"}, cancelled[0])
	assert.Equal(t, map[string]any{fieldCommandType: "V3CancelOrder", "tradingAccountId": testAccount, "symbol": "ETHUSDC", "clientOrderId": "99"}, cancelled[1])
}

func TestQueryOrder(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	var page struct {
		Data []json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(readTestData(t, "orders_page.json")), &page))
	body := page.Data[0]

	transport.GET("/trading-api/v2/orders/797735387747975680", func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, testAccount, req.URL.Query().Get("tradingAccountId"))
		return jsonResponse(string(body)), nil
	})
	transport.GET("/trading-api/v2/orders/client-order-id/1798190000000001", func(req *http.Request) (*http.Response, error) {
		return jsonResponse(string(body)), nil
	})

	o, err := ex.QueryOrder(context.Background(), types.OrderQuery{Symbol: testSymbol, OrderID: "797735387747975680"})
	require.NoError(t, err)
	assert.Equal(t, uint64(797735387747975680), o.OrderID)

	o, err = ex.QueryOrder(context.Background(), types.OrderQuery{Symbol: testSymbol, ClientOrderID: "1798190000000001"})
	require.NoError(t, err)
	assert.Equal(t, "1798190000000001", o.ClientOrderID)

	_, err = ex.QueryOrder(context.Background(), types.OrderQuery{Symbol: testSymbol})
	assert.Error(t, err)
}

func TestQueryOrderTrades_FallsBackToTheHistory(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	transport.GET("/trading-api/v1/trades", func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, "797735387747975680", req.URL.Query().Get("orderId"))
		return jsonResponse(`{"data":[],"links":{"next":null,"previous":null}}`), nil
	})
	transport.GET("/trading-api/v1/history/trades", func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, "797735387747975680", req.URL.Query().Get("orderId"))
		return jsonResponse(readTestData(t, "trades_page.json")), nil
	})

	trades, err := ex.QueryOrderTrades(context.Background(), types.OrderQuery{Symbol: testSymbol, OrderUUID: "797735387747975680"})
	require.NoError(t, err)
	require.Len(t, trades, 1)

	tr := trades[0]
	assert.Equal(t, uint64(100140000131522122), tr.ID)
	assert.Equal(t, uint64(797735387747975680), tr.OrderID)
	assert.True(t, tr.IsBuyer)
	assert.True(t, tr.IsMaker)
	assert.Equal(t, fixedpoint.MustNewFromString("250.6025"), tr.QuoteQuantity)
	assert.Equal(t, fixedpoint.MustNewFromString("0.0501"), tr.Fee)
	assert.Equal(t, "USDC", tr.FeeCurrency, "the quote fee is in the quote asset")
}

func TestToGlobalTrade_BaseFee(t *testing.T) {
	tr := toGlobalTrade(bullishapi.Trade{
		TradeID: "1", OrderID: "2", Symbol: testSymbol, Side: bullishapi.SideBuy, IsTaker: true,
		BaseFee: fixedpoint.MustNewFromString("0.00001"), QuoteFee: fixedpoint.Zero,
	}, types.Market{BaseCurrency: "BTC", QuoteCurrency: "USDC"})
	assert.Equal(t, "BTC", tr.FeeCurrency)
	assert.Equal(t, fixedpoint.MustNewFromString("0.00001"), tr.Fee)
	assert.False(t, tr.IsMaker)
}

func TestHistoryWindows(t *testing.T) {
	now := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour

	w := historyWindows(now.Add(-10*day), time.Time{}, now)
	require.Len(t, w, 2)
	assert.Equal(t, [2]time.Time{now.Add(-10 * day), now.Add(-3 * day)}, w[0])
	assert.Equal(t, [2]time.Time{now.Add(-3 * day), now}, w[1], "a zero until is now")

	w = historyWindows(now.Add(-200*day), now.Add(-80*day), now)
	require.Len(t, w, 2)
	assert.Equal(t, now.Add(-historyRetention), w[0][0], "clamped to the retention")
	assert.Equal(t, now.Add(-80*day), w[1][1])

	assert.Empty(t, historyWindows(now.Add(-200*day), now.Add(-100*day), now), "entirely past the retention")
}

func TestQueryClosedOrders_SkipsEmptyWindows(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	var windows []string
	transport.GET("/trading-api/v2/history/orders", func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		windows = append(windows, q.Get("createdAtDatetime[gte]"))
		if len(windows) == 1 || q.Get("_nextPage") != "" {
			return jsonResponse(`{"data":[],"links":{"next":null,"previous":null}}`), nil
		}

		return jsonResponse(readTestData(t, "orders_page.json")), nil
	})

	since := time.Now().Add(-10 * 24 * time.Hour)

	orders, err := ex.QueryClosedOrders(context.Background(), testSymbol, since, time.Time{}, 0)
	require.NoError(t, err)

	require.Len(t, windows, 3, "the empty first window moves on to the next, which has two pages")
	assert.Equal(t, bullishapi.FormatDatetime(since), windows[0])
	assert.Equal(t, bullishapi.FormatDatetime(since.Add(historyWindow)), windows[1])
	assert.Equal(t, windows[1], windows[2], "the second page of the same window")

	// the open order of the fixture is left out, the cancelled one stays
	require.Len(t, orders, 1)
	assert.Equal(t, types.OrderStatusCanceled, orders[0].Status)
}

func TestQueryTrades(t *testing.T) {
	ex, transport := newMockExchange(t, testAccount)

	transport.GET("/trading-api/v1/history/trades", func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		assert.Equal(t, testSymbol, q.Get("symbol"))
		assert.NotEmpty(t, q.Get("createdAtDatetime[gte]"))
		assert.NotEmpty(t, q.Get("createdAtDatetime[lte]"))
		return jsonResponse(readTestData(t, "trades_page.json")), nil
	})

	since := time.Now().Add(-time.Hour)
	trades, err := ex.QueryTrades(context.Background(), testSymbol, &types.TradeQueryOptions{StartTime: &since, Limit: 10})
	require.NoError(t, err)
	require.Len(t, trades, 1)
	assert.Equal(t, "USDC", trades[0].FeeCurrency)
}

func TestToGlobalOrderStatus(t *testing.T) {
	zero, one, two := fixedpoint.Zero, fixedpoint.One, fixedpoint.NewFromInt(2)
	assert.Equal(t, types.OrderStatusNew, toGlobalOrderStatus(bullishapi.OrderStatusOpen, two, zero))
	assert.Equal(t, types.OrderStatusPartiallyFilled, toGlobalOrderStatus(bullishapi.OrderStatusOpen, two, one))
	assert.Equal(t, types.OrderStatusFilled, toGlobalOrderStatus(bullishapi.OrderStatusClosed, two, two))
	assert.Equal(t, types.OrderStatusCanceled, toGlobalOrderStatus(bullishapi.OrderStatusCancelled, two, one))
	assert.Equal(t, types.OrderStatusRejected, toGlobalOrderStatus(bullishapi.OrderStatusRejected, two, zero))

	// the order history reports a cancelled order as CLOSED
	assert.Equal(t, types.OrderStatusCanceled, toGlobalOrderStatus(bullishapi.OrderStatusClosed, two, zero))
	assert.Equal(t, types.OrderStatusCanceled, toGlobalOrderStatus(bullishapi.OrderStatusClosed, two, one), "a cancelled partial fill")
}

func TestPrecisionStep(t *testing.T) {
	assert.Equal(t, fixedpoint.One, precisionStep(0))
	assert.Equal(t, fixedpoint.MustNewFromString("0.1"), precisionStep(1))
	assert.Equal(t, fixedpoint.MustNewFromString("0.00000001"), precisionStep(8))
}

func TestPaginate_StopsOnARepeatedCursor(t *testing.T) {
	calls := 0
	link := "/x?_nextPage=same"
	out, err := paginate(context.Background(), func(ctx context.Context, cursor string) ([]int, bullishapi.Links, error) {
		calls++
		return []int{calls}, bullishapi.Links{Next: &link}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2}, out)
	assert.Equal(t, 2, calls)
}
