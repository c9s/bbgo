package krakenfutures

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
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

// TestStream_PublicIntegration subscribes the public channels of BTCUSD on the live Unified
// WebSocket; set TEST_KRAKENFUTURES_STREAM=1.
func TestStream_PublicIntegration(t *testing.T) {
	skipInCI(t)
	if os.Getenv("TEST_KRAKENFUTURES_STREAM") != "1" {
		t.Skip("set TEST_KRAKENFUTURES_STREAM=1 to run the live public stream test")
	}

	ex, err := New("", "")
	require.NoError(t, err)

	s := NewStream(ex)
	s.SetPublicOnly()
	s.Subscribe(types.BookChannel, "BTCUSD", types.SubscribeOptions{Depth: types.DepthLevel5})
	s.Subscribe(types.BookTickerChannel, "BTCUSD", types.SubscribeOptions{})
	s.Subscribe(types.MarketTradeChannel, "BTCUSD", types.SubscribeOptions{})
	s.Subscribe(types.KLineChannel, "BTCUSD", types.SubscribeOptions{Interval: types.Interval1m})

	snapshotC := make(chan types.SliceOrderBook, 1)
	updateC := make(chan types.SliceOrderBook, 1)
	tickerC := make(chan types.BookTicker, 1)
	klineC := make(chan types.KLine, 1)
	s.OnBookSnapshot(func(b types.SliceOrderBook) { trySend(snapshotC, b) })
	s.OnBookUpdate(func(b types.SliceOrderBook) { trySend(updateC, b) })
	s.OnBookTickerUpdate(func(b types.BookTicker) { trySend(tickerC, b) })
	s.OnKLine(func(k types.KLine) { trySend(klineC, k) })

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, s.Connect(ctx))
	defer func() { _ = s.Close() }()

	snapshot := receive(t, ctx, snapshotC, "book snapshot")
	assert.Equal(t, "BTCUSD", snapshot.Symbol)
	assert.Len(t, snapshot.Bids, 10)
	bid, _ := snapshot.BestBid()
	ask, _ := snapshot.BestAsk()
	assert.True(t, bid.Price.Compare(ask.Price) < 0)

	receive(t, ctx, updateC, "book update")

	ticker := receive(t, ctx, tickerC, "ticker")
	assert.True(t, ticker.Buy.Compare(ticker.Sell) < 0)

	k := receive(t, ctx, klineC, "kline")
	assert.Equal(t, types.Interval1m, k.Interval)
	t.Logf("book %s / %s, kline %s close %s", bid.Price, ask.Price, k.StartTime, k.Close)
}

// TestStream_PrivateIntegration authenticates the private channels of the live Unified
// WebSocket with a token minted by the Kraken (spot) api key in KRAKEN_API_KEY /
// KRAKEN_API_SECRET, and checks that the executions and positions subscriptions are accepted;
// set TEST_KRAKENFUTURES_STREAM=1. It only subscribes, it places nothing.
func TestStream_PrivateIntegration(t *testing.T) {
	skipInCI(t)
	if os.Getenv("TEST_KRAKENFUTURES_STREAM") != "1" {
		t.Skip("set TEST_KRAKENFUTURES_STREAM=1 to run the live private stream test")
	}

	testutil.LoadDotEnv(t, ".env.local")
	wsKey, wsSecret := os.Getenv("KRAKEN_API_KEY"), os.Getenv("KRAKEN_API_SECRET")
	if wsKey == "" || wsSecret == "" {
		t.Skip("set KRAKEN_API_KEY / KRAKEN_API_SECRET, a Kraken (spot) api key, to mint the websocket token")
	}

	ex, err := New(os.Getenv("KRAKENFUTURES_API_KEY"), os.Getenv("KRAKENFUTURES_API_SECRET"))
	require.NoError(t, err)
	require.NoError(t, ex.SetWebSocketCredentials(wsKey, wsSecret))

	s := NewStream(ex)

	authC := make(chan struct{}, 1)
	positionsC := make(chan types.FuturesPositionMap, 1)
	acks := make(chan string, 8)
	s.OnAuth(func() { trySend(authC, struct{}{}) })
	s.OnFuturesPositionSnapshot(func(m types.FuturesPositionMap) { trySend(positionsC, m) })
	s.OnResponse(func(r *krakenapi.WebSocketResponse) {
		if result, err := r.ParseResult(); err == nil {
			ok := "ok"
			if !r.Success {
				ok = r.Error
			}
			trySend(acks, result.Channel+":"+ok)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, s.Connect(ctx))
	defer func() { _ = s.Close() }()

	receive(t, ctx, authC, "auth (executions acknowledgement)")

	seen := map[string]string{}
	for len(seen) < 3 {
		ack := receive(t, ctx, acks, "subscription acknowledgements")
		for i := 0; i < len(ack); i++ {
			if ack[i] == ':' {
				seen[ack[:i]] = ack[i+1:]
			}
		}
	}
	assert.Equal(t, map[string]string{"executions": "ok", "positions": "ok", "balances": "ok"}, seen)

	positions := receive(t, ctx, positionsC, "positions snapshot")
	t.Logf("%d open positions", len(positions))
}

func trySend[T any](c chan T, v T) {
	select {
	case c <- v:
	default:
	}
}

func receive[T any](t *testing.T, ctx context.Context, c chan T, what string) T {
	t.Helper()

	select {
	case v := <-c:
		return v
	case <-ctx.Done():
		t.Fatalf("timed out waiting for the %s", what)
	}

	var zero T
	return zero
}
