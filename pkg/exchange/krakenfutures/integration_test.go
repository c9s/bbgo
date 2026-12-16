package krakenfutures

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testutil"
	"github.com/c9s/bbgo/pkg/types"
)

func skipInCI(t *testing.T) {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}
}

// TestExchange_Public runs against the live public api; set TEST_KRAKENFUTURES_PUBLIC=1.
func TestExchange_Public(t *testing.T) {
	skipInCI(t)
	if os.Getenv("TEST_KRAKENFUTURES_PUBLIC") != "1" {
		t.Skip("set TEST_KRAKENFUTURES_PUBLIC=1 to run the live public test")
	}

	ctx := context.Background()
	ex, err := New("", "")
	require.NoError(t, err)

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	btc, ok := markets["BTCUSD"]
	require.True(t, ok)
	assert.Equal(t, "PF_XBTUSD", btc.LocalSymbol)
	t.Logf("%d markets; BTCUSD tick %s step %s", len(markets), btc.TickSize, btc.StepSize)

	ticker, err := ex.QueryTicker(ctx, "BTCUSD")
	require.NoError(t, err)
	assert.True(t, ticker.Buy.Compare(ticker.Sell) < 0)

	tickers, err := ex.QueryTickers(ctx, "BTCUSD", "ETHUSD")
	require.NoError(t, err)
	assert.Len(t, tickers, 2)

	book, _, err := ex.QueryDepth(ctx, "BTCUSD")
	require.NoError(t, err)
	bid, ok := book.BestBid()
	require.True(t, ok)
	ask, ok := book.BestAsk()
	require.True(t, ok)
	assert.True(t, bid.Price.Compare(ask.Price) < 0, "the bids are sorted best first")
	assert.True(t, book.Bids[0].Price.Compare(book.Bids[len(book.Bids)-1].Price) > 0)

	start := time.Now().Add(-5 * time.Hour).Truncate(time.Hour)
	klines, err := ex.QueryKLines(ctx, "BTCUSD", types.Interval1h, types.KLineQueryOptions{StartTime: &start, Limit: 3})
	require.NoError(t, err)
	require.Len(t, klines, 3)
	assert.True(t, start.Equal(klines[0].StartTime.Time()))
	assert.True(t, klines[0].Closed)
}

// getPrivateExchangeOrSkip returns the exchange authenticated with the Derivatives api key in
// KRAKENFUTURES_API_KEY / KRAKENFUTURES_API_SECRET, when TEST_KRAKENFUTURES=1;
// KRAKENFUTURES_DEMO=1 selects demo-futures.kraken.com. The credentials are never logged.
func getPrivateExchangeOrSkip(t *testing.T) *Exchange {
	skipInCI(t)
	testutil.LoadDotEnv(t, ".env.local")

	key, secret := os.Getenv("KRAKENFUTURES_API_KEY"), os.Getenv("KRAKENFUTURES_API_SECRET")
	if os.Getenv("TEST_KRAKENFUTURES") != "1" || key == "" || secret == "" {
		t.Skip("set TEST_KRAKENFUTURES=1 and KRAKENFUTURES_API_KEY / KRAKENFUTURES_API_SECRET to run the private tests")
	}

	newExchange := New
	if os.Getenv("KRAKENFUTURES_DEMO") == "1" {
		newExchange = NewDemo
	}

	ex, err := newExchange(key, secret)
	require.NoError(t, err)
	return ex
}

// TestExchange_PrivateQueries only reads the account.
func TestExchange_PrivateQueries(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)
	ctx := context.Background()

	account, err := ex.QueryAccount(ctx)
	require.NoError(t, err)
	t.Logf("margin equity %s, available margin %s", account.FuturesInfo.TotalMarginBalance, account.FuturesInfo.AvailableBalance)
	for currency, b := range account.Balances() {
		t.Logf("balance %s: available %s locked %s", currency, b.Available, b.Locked)
	}

	orders, err := ex.QueryOpenOrders(ctx, "")
	require.NoError(t, err)
	t.Logf("%d open orders", len(orders))

	risks, err := ex.QueryPositionRisk(ctx)
	require.NoError(t, err)
	for _, r := range risks {
		t.Logf("position %s %s %s @ %s, mark %s, upnl %s", r.Symbol, r.PositionSide, r.PositionAmount, r.EntryPrice, r.MarkPrice, r.UnrealizedPnL)
	}

	since := time.Now().Add(-30 * 24 * time.Hour)
	trades, err := ex.QueryTrades(ctx, "BTCUSD", &types.TradeQueryOptions{StartTime: &since})
	require.NoError(t, err)
	t.Logf("%d BTCUSD trades in 30 days", len(trades))

	closed, err := ex.QueryClosedOrders(ctx, "BTCUSD", since, time.Now(), 0)
	require.NoError(t, err)
	t.Logf("%d BTCUSD closed orders in 30 days", len(closed))
}

// TestExchange_PrivateOrderLifecycle places a post-only buy 20% under the best bid, which
// cannot fill, queries it and cancels it. It needs TEST_KRAKENFUTURES_ORDER=1 on top of the
// private test settings, and margin for the minimum size.
func TestExchange_PrivateOrderLifecycle(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)
	if os.Getenv("TEST_KRAKENFUTURES_ORDER") != "1" {
		t.Skip("set TEST_KRAKENFUTURES_ORDER=1 to place and cancel a real order")
	}

	ctx := context.Background()
	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market := markets["BTCUSD"]

	ticker, err := ex.QueryTicker(ctx, "BTCUSD")
	require.NoError(t, err)

	price := market.TruncatePrice(ticker.Buy.Mul(fixedpoint.NewFromFloat(0.8)))
	clientOrderID := "bbgo-kf-" + strconv.FormatInt(time.Now().UnixMilli(), 10)

	created, err := ex.SubmitOrder(ctx, types.SubmitOrder{
		ClientOrderID: clientOrderID,
		Symbol:        "BTCUSD",
		Market:        market,
		Side:          types.SideTypeBuy,
		Type:          types.OrderTypeLimitMaker,
		Quantity:      market.MinQuantity,
		Price:         price,
	})
	require.NoError(t, err)
	t.Logf("created %s at %s", created.UUID, price)

	cancelled := false
	defer func() {
		if !cancelled {
			_ = ex.CancelOrders(ctx, *created)
		}
	}()

	open, err := ex.QueryOpenOrders(ctx, "BTCUSD")
	require.NoError(t, err)
	found := false
	for _, o := range open {
		if o.UUID == created.UUID {
			found = true
			assert.Equal(t, clientOrderID, o.ClientOrderID)
			assert.Equal(t, types.OrderTypeLimitMaker, o.Type)
			assert.Equal(t, 0, price.Compare(o.Price))
		}
	}
	assert.True(t, found, "the order is open")

	queried, err := ex.QueryOrder(ctx, types.OrderQuery{ClientOrderID: clientOrderID})
	require.NoError(t, err)
	assert.Equal(t, created.UUID, queried.UUID)
	assert.Equal(t, types.OrderStatusNew, queried.Status)

	require.NoError(t, ex.CancelOrders(ctx, *created))
	cancelled = true

	queried, err = ex.QueryOrder(ctx, types.OrderQuery{OrderUUID: created.UUID})
	require.NoError(t, err)
	assert.Equal(t, types.OrderStatusCanceled, queried.Status)
}
