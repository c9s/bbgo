package bullishapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testutil"
)

// The live integration test exercises every request of this package against the production
// API. It needs an HMAC key:
//
//	TEST_BULLISH=1 BULLISH_API_KEY=... BULLISH_API_SECRET=... go test ./pkg/exchange/bullish/bullishapi -run Integration -v
//
// BULLISH_TRADING_ACCOUNT_ID picks the trading account; the primary account is used otherwise.
// The order commands (create, amend, cancel, cancel all) only run with TEST_BULLISH_ORDERS=1.
// They place a limit buy far below the market, at the minimum quantity, and always cancel
// every order of the account on the way out.
//
// Besides checking that each response decodes, the test logs the fields the API sends that
// the response types do not declare, so that a schema drift shows up in the log.

const integrationSymbol = "BTCUSDC"

// bodyRecorder keeps the last response body of each path, for the field check.
type bodyRecorder struct {
	next http.RoundTripper

	mu     sync.Mutex
	bodies map[string][]byte
}

func (r *bodyRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.next.RoundTrip(req)
	if err != nil {
		return resp, err
	}

	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))

	r.mu.Lock()
	r.bodies[req.Method+" "+req.URL.Path] = body
	r.mu.Unlock()
	return resp, nil
}

func (r *bodyRecorder) body(key string) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[key]
}

// undeclaredFields returns the JSON object keys of raw that typ does not declare, as dotted
// paths. Arrays are walked element by element and reported once per path.
func undeclaredFields(raw []byte, typ reflect.Type) []string {
	var v interface{}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}

	seen := map[string]struct{}{}
	walkFields(v, typ, "", seen)

	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}

	sort.Strings(out)
	return out
}

func walkFields(v interface{}, typ reflect.Type, path string, seen map[string]struct{}) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}

	switch val := v.(type) {
	case []interface{}:
		if typ.Kind() != reflect.Slice && typ.Kind() != reflect.Array {
			return
		}

		for _, e := range val {
			walkFields(e, typ.Elem(), path+"[]", seen)
		}

	case map[string]interface{}:
		if typ.Kind() != reflect.Struct || typ.PkgPath() != reflect.TypeOf(Order{}).PkgPath() {
			return
		}

		fields := map[string]reflect.Type{}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "" || name == "-" {
				continue
			}

			fields[name] = f.Type
		}

		for k, e := range val {
			ft, ok := fields[k]
			if !ok {
				seen[strings.TrimPrefix(path+"."+k, ".")] = struct{}{}
				continue
			}

			walkFields(e, ft, path+"."+k, seen)
		}
	}
}

func TestClient_Integration(t *testing.T) {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}

	key, secret, ok := testutil.IntegrationTestConfigured(t, "BULLISH")
	if !ok {
		t.Skip("TEST_BULLISH, BULLISH_API_KEY and BULLISH_API_SECRET are not configured")
	}

	recorder := &bodyRecorder{next: http.DefaultTransport, bodies: map[string][]byte{}}
	c := NewClient()
	c.HttpClient = &http.Client{Transport: recorder, Timeout: defaultHTTPTimeout}
	require.NoError(t, c.Auth(key, secret))

	checkFields := func(t *testing.T, method, path string, v interface{}) {
		t.Helper()
		body := recorder.body(method + " " + path)
		if extra := undeclaredFields(body, reflect.TypeOf(v)); len(extra) > 0 {
			t.Logf("%s %s: fields not declared by %T: %s", method, path, v, strings.Join(extra, ", "))
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var market *Market

	t.Run("GetTimeRequest", func(t *testing.T) {
		st, err := c.NewGetTimeRequest().Do(ctx)
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now(), st.Timestamp.Time(), time.Minute)
		checkFields(t, "GET", "/trading-api/v1/time", st)
	})

	t.Run("GetNonceRequest", func(t *testing.T) {
		n, err := c.NewGetNonceRequest().Do(ctx)
		require.NoError(t, err)
		assert.Less(t, n.LowerBound, n.UpperBound)
		checkFields(t, "GET", "/trading-api/v1/nonce", n)
	})

	t.Run("GetMarketsRequest", func(t *testing.T) {
		markets, err := c.NewGetMarketsRequest().Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, markets)
		checkFields(t, "GET", "/trading-api/v1/markets", markets)
	})

	t.Run("GetMarketRequest", func(t *testing.T) {
		m, err := c.NewGetMarketRequest(integrationSymbol).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, integrationSymbol, m.Symbol)
		assert.Equal(t, MarketTypeSpot, m.MarketType)
		assert.True(t, m.TickSize.Sign() > 0, "tick size")
		assert.True(t, m.MinQuantityLimit.Sign() > 0, "min quantity")
		market = m
		checkFields(t, "GET", "/trading-api/v1/markets/"+integrationSymbol, m)
	})

	t.Run("GetTickRequest", func(t *testing.T) {
		tick, err := c.NewGetTickRequest(integrationSymbol).Do(ctx)
		require.NoError(t, err)
		assert.True(t, tick.BestBid.Sign() > 0)
		assert.True(t, tick.BestAsk.Compare(tick.BestBid) > 0)
		checkFields(t, "GET", "/trading-api/v1/markets/"+integrationSymbol+"/tick", tick)
	})

	t.Run("GetOrderBookRequest", func(t *testing.T) {
		book, err := c.NewGetOrderBookRequest(integrationSymbol).Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, book.Bids)
		require.NotEmpty(t, book.Asks)
		assert.True(t, book.Bids[0].Price.Compare(book.Asks[0].Price) < 0, "bids below asks")
		assert.True(t, book.Bids[0].Price.Compare(book.Bids[len(book.Bids)-1].Price) >= 0, "bids descend")
		checkFields(t, "GET", "/trading-api/v1/markets/"+integrationSymbol+"/orderbook/hybrid", book)
	})

	t.Run("GetMarketTradesRequest", func(t *testing.T) {
		trades, err := c.NewGetMarketTradesRequest(integrationSymbol).Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, trades)
		assert.Equal(t, integrationSymbol, trades[0].Symbol)
		checkFields(t, "GET", "/trading-api/v1/markets/"+integrationSymbol+"/trades", trades)
	})

	t.Run("GetCandlesRequest", func(t *testing.T) {
		end := time.Now().Truncate(time.Minute)
		start := end.Add(-150 * time.Minute)

		page, err := c.NewGetCandlesRequest(integrationSymbol, TimeBucket1m).
			TimeRange(start, end).PageSize(PageSize100).Do(ctx)
		require.NoError(t, err)
		require.Len(t, page.Data, 100)
		next := page.Links.NextPage()
		require.NotEmpty(t, next, "150 candles take two pages")
		checkFields(t, "GET", "/trading-api/v1/markets/"+integrationSymbol+"/candle", page)

		page2, err := c.NewGetCandlesRequest(integrationSymbol, TimeBucket1m).
			TimeRange(start, end).PageSize(PageSize100).NextPage(next).Do(ctx)
		require.NoError(t, err)
		assert.Len(t, page2.Data, 51, "the range is inclusive on both ends")
		assert.True(t, page2.Data[0].CreatedAtTimestamp.Time().Before(page.Data[len(page.Data)-1].CreatedAtTimestamp.Time()),
			"newest first, the next page is older")
	})

	t.Run("GetTradingAccountsRequest", func(t *testing.T) {
		accounts, err := c.NewGetTradingAccountsRequest().Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, accounts)
		checkFields(t, "GET", "/trading-api/v1/accounts/trading-accounts", accounts)
	})

	accounts, err := c.NewGetTradingAccountsRequest().Do(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, accounts)

	account := accounts[0]
	if id := os.Getenv("BULLISH_TRADING_ACCOUNT_ID"); id != "" {
		for _, a := range accounts {
			if a.TradingAccountID == id {
				account = a
			}
		}
	} else {
		for _, a := range accounts {
			if a.IsPrimaryAccount == "true" {
				account = a
			}
		}
	}

	accountID := account.TradingAccountID
	c.SetRateLimitToken(account.RateLimitToken)

	t.Run("GetAssetAccountsRequest", func(t *testing.T) {
		assets, err := c.NewGetAssetAccountsRequest(accountID).Do(ctx)
		require.NoError(t, err)
		for _, a := range assets {
			assert.Equal(t, accountID, a.TradingAccountID)
		}
		checkFields(t, "GET", "/trading-api/v1/accounts/asset", assets)
	})

	t.Run("GetOrdersRequest", func(t *testing.T) {
		page, err := c.NewGetOrdersRequest(accountID).Symbol(integrationSymbol).
			Status(OrderStatusOpen).PageSize(PageSize25).Do(ctx)
		require.NoError(t, err)
		checkFields(t, "GET", "/trading-api/v2/orders", page)
	})

	t.Run("GetOrderHistoryRequest", func(t *testing.T) {
		end := time.Now()
		page, err := c.NewGetOrderHistoryRequest(accountID).Symbol(integrationSymbol).
			TimeRange(end.Add(-7*24*time.Hour), end).PageSize(PageSize25).Do(ctx)
		require.NoError(t, err)
		checkFields(t, "GET", "/trading-api/v2/history/orders", page)
	})

	t.Run("GetTradesRequest", func(t *testing.T) {
		page, err := c.NewGetTradesRequest(accountID).Symbol(integrationSymbol).PageSize(PageSize25).Do(ctx)
		require.NoError(t, err)
		checkFields(t, "GET", "/trading-api/v1/trades", page)
	})

	t.Run("GetTradeHistoryRequest", func(t *testing.T) {
		end := time.Now()
		page, err := c.NewGetTradeHistoryRequest(accountID).Symbol(integrationSymbol).
			TimeRange(end.Add(-7*24*time.Hour), end).PageSize(PageSize25).Do(ctx)
		require.NoError(t, err)
		checkFields(t, "GET", "/trading-api/v1/history/trades", page)
	})

	t.Run("GetOrderRequest_NotFound", func(t *testing.T) {
		_, err := c.NewGetOrderRequest(accountID, "1").Do(ctx)
		require.Error(t, err)
		var apiErr *APIError
		if assert.True(t, errors.As(err, &apiErr), "an *APIError, got %T %v", err, err) {
			t.Logf("unknown order id: %v", apiErr)
		}
	})

	if os.Getenv("TEST_BULLISH_ORDERS") != "1" {
		t.Log("set TEST_BULLISH_ORDERS=1 to run the order commands")
		return
	}

	require.NotNil(t, market, "the market of "+integrationSymbol)
	testOrderCommands(ctx, t, c, recorder, accountID, market)

	if os.Getenv("TEST_BULLISH_FILLS") != "1" {
		t.Log("set TEST_BULLISH_FILLS=1 to trade: a market buy and an IOC sell of the minimum quantity")
		return
	}

	testFills(ctx, t, c, recorder, accountID, market)
}

// testFills trades for real: a market buy of 1.1 times the minimum quantity, then a limit IOC
// sell of the minimum quantity below the best bid. Each run costs the spread and the fees,
// and leaves a tenth of the minimum quantity in the account. It reads the trades and the closed orders back.
func testFills(
	ctx context.Context, t *testing.T, c *RestClient, recorder *bodyRecorder, accountID string, market *Market,
) {
	qp := int(market.QuantityPrecision.Int64())
	pp := int(market.PricePrecision.Int64())

	baseAvailable := func() fixedpoint.Value {
		assets, err := c.NewGetAssetAccountsRequest(accountID).Do(ctx)
		require.NoError(t, err)
		for _, a := range assets {
			if a.AssetSymbol == market.BaseSymbol {
				return a.AvailableQuantity
			}
		}

		return fixedpoint.Zero
	}

	// waitClosed waits for the order to leave OPEN and returns it with its trades.
	waitClosed := func(t *testing.T, clientOrderID string) (*Order, []Trade) {
		var order *Order
		require.Eventually(t, func() bool {
			o, err := c.NewGetOrderByClientOrderIDRequest(accountID, clientOrderID).Do(ctx)
			if err != nil {
				return false
			}

			order = o
			return o.Status != OrderStatusOpen
		}, 15*time.Second, time.Second)

		t.Logf("order: type=%s side=%s status=%s reason=%q code=%v qty=%s filled=%s avg=%s quote=%s baseFeeRate=%s quoteFeeRate=%s",
			order.Type, order.Side, order.Status, order.StatusReason, order.StatusReasonCode, order.Quantity,
			order.QuantityFilled, order.AverageFillPrice, order.QuoteAmount, order.BaseFeeRate, order.QuoteFeeRate)
		checkUndeclared(t, recorder, "GET", "/trading-api/v2/orders/client-order-id/"+clientOrderID, order)

		var trades []Trade
		require.Eventually(t, func() bool {
			page, err := c.NewGetTradesRequest(accountID).OrderID(order.OrderID).Do(ctx)
			if err != nil {
				return false
			}

			trades = page.Data
			return len(trades) > 0
		}, 15*time.Second, time.Second, "the trades of the order")

		checkUndeclared(t, recorder, "GET", "/trading-api/v1/trades", &TradePage{})
		filled := fixedpoint.Zero
		for _, tr := range trades {
			t.Logf("trade: id=%s side=%s taker=%v price=%s qty=%s quote=%s baseFee=%s quoteFee=%s rebate=%s %s client=%s at=%s",
				tr.TradeID, tr.Side, tr.IsTaker, tr.Price, tr.Quantity, tr.QuoteAmount, tr.BaseFee, tr.QuoteFee,
				tr.TradeRebateAmount, tr.TradeRebateAssetSymbol, tr.ClientOrderID, tr.CreatedAtTimestamp.Time())
			assert.Equal(t, order.OrderID, tr.OrderID)
			assert.Equal(t, clientOrderID, tr.ClientOrderID)
			assert.Equal(t, order.Side, tr.Side)
			filled = filled.Add(tr.Quantity)
		}

		assert.Equal(t, 0, filled.Compare(order.QuantityFilled), "the trades add up to the filled quantity")
		return order, trades
	}

	before := baseAvailable()
	buyQuantity := market.MinQuantityLimit.Mul(fixedpoint.NewFromFloat(1.1))
	buyClientOrderID := strconv.FormatInt(time.Now().UnixMilli(), 10)

	t.Run("MarketBuy", func(t *testing.T) {
		resp, err := c.NewCreateOrderRequest(accountID).
			Symbol(integrationSymbol).
			OrderType(OrderTypeMarket).
			Side(SideBuy).
			Quantity(buyQuantity.FormatString(qp)).
			TimeInForce(TimeInForceIOC).
			ClientOrderID(buyClientOrderID).
			Do(ctx)
		require.NoError(t, err)
		t.Logf("market buy: %+v", resp)

		order, trades := waitClosed(t, buyClientOrderID)
		assert.Equal(t, OrderTypeNameMarket, order.Type)
		assert.Equal(t, OrderStatusClosed, order.Status)
		assert.Equal(t, 0, order.QuantityFilled.Compare(buyQuantity), "a market buy quantity is in the base asset")
		assert.True(t, trades[0].IsTaker)
	})

	t.Run("TradeHistory", func(t *testing.T) {
		end := time.Now().Add(time.Minute)
		require.Eventually(t, func() bool {
			page, err := c.NewGetTradeHistoryRequest(accountID).Symbol(integrationSymbol).
				TimeRange(end.Add(-time.Hour), end).Do(ctx)
			return err == nil && len(page.Data) > 0
		}, 30*time.Second, 2*time.Second, "the trade shows up in the history")
	})

	// A sell of the whole balance is rejected for insufficient balance (verified: 0.00011 and
	// 0.00010989 out of 0.00011 BTC were, 0.0001 was not), so it sells the minimum quantity
	// back and leaves the rest of the buy as dust.
	sellQuantity := market.MinQuantityLimit
	bought := baseAvailable().Sub(before)
	t.Logf("bought %s (%s more available), sells %s", buyQuantity, bought, sellQuantity)
	if bought.Compare(sellQuantity) <= 0 {
		t.Logf("not enough was bought to sell %s back", sellQuantity)
		return
	}

	t.Run("LimitIOCSell", func(t *testing.T) {
		tick, err := c.NewGetTickRequest(integrationSymbol).Do(ctx)
		require.NoError(t, err)

		price := tick.BestBid.Mul(fixedpoint.NewFromFloat(0.99))
		price = price.Div(market.TickSize).Floor().Mul(market.TickSize)
		clientOrderID := strconv.FormatInt(time.Now().UnixMilli(), 10)

		_, err = c.NewCreateOrderRequest(accountID).
			Symbol(integrationSymbol).
			OrderType(OrderTypeLimit).
			Side(SideSell).
			Price(price.FormatString(pp)).
			Quantity(sellQuantity.FormatString(qp)).
			TimeInForce(TimeInForceIOC).
			ClientOrderID(clientOrderID).
			Do(ctx)
		require.NoError(t, err)

		order, trades := waitClosed(t, clientOrderID)
		assert.Equal(t, OrderStatusClosed, order.Status)
		assert.True(t, trades[0].Price.Compare(price) >= 0, "an IOC sell fills at or above its limit")
	})
}

// testOrderCommands creates a limit buy at half the best bid, reads it back by order id and
// client order id, amends and cancels it, then cancels all orders of the market and of the
// account. On a funded account the order rests, and the amendment and the cancellation are
// checked on the order itself. An unfunded account sees its order rejected, which still
// exercises every request.
func testOrderCommands(
	ctx context.Context, t *testing.T, c *RestClient, recorder *bodyRecorder, accountID string, market *Market,
) {
	defer func() {
		resp, err := c.NewCancelAllOrdersRequest(accountID).Do(context.WithoutCancel(ctx))
		t.Logf("cleanup cancel all: %+v %v", resp, err)
	}()

	tick, err := c.NewGetTickRequest(integrationSymbol).Do(ctx)
	require.NoError(t, err)

	price := tick.BestBid.Div(fixedpoint.NewFromInt(2))
	price = price.Div(market.TickSize).Floor().Mul(market.TickSize)
	priceStr := price.FormatString(int(market.PricePrecision.Int64()))
	quantityStr := market.MinQuantityLimit.FormatString(int(market.QuantityPrecision.Int64()))
	clientOrderID := strconv.FormatInt(time.Now().UnixMilli(), 10)

	var orderID string

	t.Run("CreateOrderRequest", func(t *testing.T) {
		resp, err := c.NewCreateOrderRequest(accountID).
			Symbol(integrationSymbol).
			OrderType(OrderTypeLimit).
			Side(SideBuy).
			Price(priceStr).
			Quantity(quantityStr).
			TimeInForce(TimeInForceGTC).
			ClientOrderID(clientOrderID).
			Do(ctx)
		require.NoError(t, err)
		t.Logf("create: %+v", resp)
		checkUndeclared(t, recorder, "POST", "/trading-api/v2/orders", resp)
		assert.Equal(t, clientOrderID, resp.ClientOrderID)
		require.NotEmpty(t, resp.OrderID)
		orderID = resp.OrderID
	})
	require.NotEmpty(t, orderID)

	// the order is created asynchronously
	var order *Order
	t.Run("GetOrderByClientOrderIDRequest", func(t *testing.T) {
		require.Eventually(t, func() bool {
			o, err := c.NewGetOrderByClientOrderIDRequest(accountID, clientOrderID).Do(ctx)
			if err != nil {
				t.Logf("not yet: %v", err)
				return false
			}

			order = o
			return true
		}, 15*time.Second, time.Second)

		t.Logf("order: status=%s reason=%q code=%v type=%s price=%s qty=%s",
			order.Status, order.StatusReason, order.StatusReasonCode, order.Type, order.Price, order.Quantity)
		assert.Equal(t, orderID, order.OrderID)
		assert.Equal(t, OrderTypeNameLimit, order.Type)
		assert.Equal(t, SideBuy, order.Side)
		assert.Equal(t, 0, order.Price.Compare(price))
		checkUndeclared(t, recorder, "GET", "/trading-api/v2/orders/client-order-id/"+clientOrderID, order)
	})

	t.Run("GetOrderRequest", func(t *testing.T) {
		o, err := c.NewGetOrderRequest(accountID, orderID).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, clientOrderID, o.ClientOrderID)
		checkUndeclared(t, recorder, "GET", "/trading-api/v2/orders/"+orderID, o)
	})

	t.Run("GetOrdersRequest_ByClientOrderID", func(t *testing.T) {
		page, err := c.NewGetOrdersRequest(accountID).ClientOrderID(clientOrderID).Do(ctx)
		require.NoError(t, err)
		t.Logf("orders of the last 24h with the client order id: %d", len(page.Data))
	})

	t.Run("GetOrderHistoryRequest_ByOrderID", func(t *testing.T) {
		page, err := c.NewGetOrderHistoryRequest(accountID).OrderID(orderID).Do(ctx)
		require.NoError(t, err)
		t.Logf("order history with the order id: %d", len(page.Data))
	})

	t.Run("GetTradesRequest_ByOrderID", func(t *testing.T) {
		page, err := c.NewGetTradesRequest(accountID).OrderID(orderID).Do(ctx)
		require.NoError(t, err)
		assert.Empty(t, page.Data, "a limit buy at half the bid does not fill")
	})

	open := order != nil && order.Status == OrderStatusOpen
	t.Logf("the order rests: %v (an unfunded account gets it rejected)", open)

	if open {
		t.Run("GetOrdersRequest_Open", func(t *testing.T) {
			page, err := c.NewGetOrdersRequest(accountID).Symbol(integrationSymbol).Status(OrderStatusOpen).Do(ctx)
			require.NoError(t, err)
			ids := make([]string, 0, len(page.Data))
			for _, o := range page.Data {
				ids = append(ids, o.OrderID)
			}
			assert.Contains(t, ids, orderID)
		})

		t.Run("GetAssetAccountsRequest_Locked", func(t *testing.T) {
			assets, err := c.NewGetAssetAccountsRequest(accountID).Do(ctx)
			require.NoError(t, err)
			for _, a := range assets {
				if a.AssetSymbol == market.QuoteSymbol {
					t.Logf("%s available=%s locked=%s", a.AssetSymbol, a.AvailableQuantity, a.LockedQuantity)
					assert.True(t, a.LockedQuantity.Sign() > 0, "the resting buy locks quote")
				}
			}
		})
	}

	amendedPrice := price.Sub(market.TickSize)
	t.Run("AmendOrderRequest", func(t *testing.T) {
		resp, err := c.NewAmendOrderRequest(accountID, integrationSymbol).
			OrderID(orderID).
			Price(amendedPrice.FormatString(int(market.PricePrecision.Int64()))).
			Quantity(quantityStr).
			OrderType(OrderTypeLimit).
			Do(ctx)
		t.Logf("amend (order open=%v): %+v %v", open, resp, err)
		if !open {
			return
		}

		require.NoError(t, err)

		var amended *Order
		require.Eventually(t, func() bool {
			o, err := c.NewGetOrderRequest(accountID, orderID).Do(ctx)
			if err != nil {
				t.Logf("not yet: %v", err)
				return false
			}

			amended = o
			return o.Price.Compare(amendedPrice) == 0
		}, 15*time.Second, time.Second, "the amended price")
		t.Logf("amended: orderId=%s clientOrderId=%s status=%s price=%s", amended.OrderID, amended.ClientOrderID, amended.Status, amended.Price)
		assert.Equal(t, OrderStatusOpen, amended.Status)
	})

	t.Run("CancelOrderRequest", func(t *testing.T) {
		resp, err := c.NewCancelOrderRequest(accountID, integrationSymbol).OrderID(orderID).Do(ctx)
		t.Logf("cancel (order open=%v): %+v %v", open, resp, err)
		if !open {
			return
		}

		require.NoError(t, err)

		var cancelled *Order
		require.Eventually(t, func() bool {
			o, err := c.NewGetOrderRequest(accountID, orderID).Do(ctx)
			if err != nil {
				return false
			}

			cancelled = o
			return o.Status == OrderStatusCancelled
		}, 15*time.Second, time.Second, "the cancelled status")
		t.Logf("cancelled: status=%s reason=%q code=%v", cancelled.Status, cancelled.StatusReason, cancelled.StatusReasonCode)
	})

	t.Run("CancelAllOrdersByMarketRequest", func(t *testing.T) {
		resp, err := c.NewCancelAllOrdersByMarketRequest(accountID, integrationSymbol).Do(ctx)
		require.NoError(t, err)
		t.Logf("cancel all by market: %+v", resp)
	})

	t.Run("CancelAllOrdersRequest", func(t *testing.T) {
		resp, err := c.NewCancelAllOrdersRequest(accountID).Do(ctx)
		require.NoError(t, err)
		t.Logf("cancel all: %+v", resp)
		checkUndeclared(t, recorder, "POST", "/trading-api/v2/command", resp)
	})

	t.Run("OrderIsClosed", func(t *testing.T) {
		require.Eventually(t, func() bool {
			o, err := c.NewGetOrderRequest(accountID, orderID).Do(ctx)
			if err != nil {
				return false
			}

			order = o
			return o.Status != OrderStatusOpen
		}, 15*time.Second, time.Second)
		t.Logf("final: status=%s reason=%q code=%v", order.Status, order.StatusReason, order.StatusReasonCode)
	})
}

func checkUndeclared(t *testing.T, recorder *bodyRecorder, method, path string, v interface{}) {
	t.Helper()
	if extra := undeclaredFields(recorder.body(method+" "+path), reflect.TypeOf(v)); len(extra) > 0 {
		t.Logf("%s %s: fields not declared by %T: %s", method, path, v, strings.Join(extra, ", "))
	}
}
