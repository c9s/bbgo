package kraken

import (
	"context"
	"fmt"
	"os"
	"path"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testutil"
	"github.com/c9s/bbgo/pkg/types"
)

// getPrivateExchangeOrSkip returns an exchange authenticated with KRAKEN_API_KEY /
// KRAKEN_API_SECRET, read from the environment or from .env.local, when TEST_KRAKEN=1.
// The credentials are never logged.
func getPrivateExchangeOrSkip(t *testing.T) *Exchange {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}

	testutil.LoadDotEnv(t, ".env.local")

	key, secret := os.Getenv("KRAKEN_API_KEY"), os.Getenv("KRAKEN_API_SECRET")
	if os.Getenv("TEST_KRAKEN") != "1" || key == "" || secret == "" {
		t.Skip("set TEST_KRAKEN=1 and KRAKEN_API_KEY / KRAKEN_API_SECRET to run the private tests")
	}

	ex, err := New(key, secret)
	require.NoError(t, err)
	return ex
}

// TestExchange_PrivateQueries only reads account data.
func TestExchange_PrivateQueries(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)
	ctx := context.Background()

	balances, err := ex.QueryAccountBalances(ctx)
	require.NoError(t, err)
	for currency, b := range balances {
		assert.Equal(t, currency, b.Currency)
		assert.True(t, b.Available.Add(b.Locked).Compare(b.Available) >= 0, "%s locked is negative", currency)
		assert.NotContains(t, currency, ".", "the non-spot wallets are skipped")
		t.Logf("balance %s: available %s locked %s", currency, b.Available, b.Locked)
	}

	account, err := ex.QueryAccount(ctx)
	require.NoError(t, err)
	assert.Equal(t, len(balances), len(account.Balances()))

	closedOrders, err := ex.client.NewGetClosedOrdersRequest().Do(ctx)
	require.NoError(t, err)

	symbols := map[string]struct{}{}
	require.NoError(t, ex.ensureSymbols(ctx))
	for _, order := range ex.toGlobalOrders(closedOrders.Closed.Orders(), "") {
		symbols[order.Symbol] = struct{}{}
		t.Logf("closed order %s %s %s %s %s qty=%s price=%s executed=%s avg=%s status=%s(%s) created=%s",
			order.UUID, order.Symbol, order.Side, order.Type, order.TimeInForce, order.Quantity, order.Price,
			order.ExecutedQuantity, order.AveragePrice, order.Status, order.OriginalStatus, order.CreationTime)

		// the adapter's queries agree with the conversion of the raw order
		queried, err := ex.QueryOrder(ctx, types.OrderQuery{Symbol: order.Symbol, OrderUUID: order.UUID})
		require.NoError(t, err)
		assert.Equal(t, order.UUID, queried.UUID)
		assert.Equal(t, order.Status, queried.Status)
	}

	rawTrades, err := ex.client.NewGetTradesHistoryRequest().Do(ctx)
	require.NoError(t, err)
	var oldest time.Time
	trades, err := ex.toGlobalTrades(rawTrades.Trades.Trades(), "")
	require.NoError(t, err)
	assert.Equal(t, len(rawTrades.Trades), len(trades), "every trade has a known symbol")
	for _, trade := range trades {
		if oldest.IsZero() || trade.Time.Time().Before(oldest) {
			oldest = trade.Time.Time()
		}
		t.Logf("trade %d order=%s %s %s price=%s qty=%s quote=%s fee=%s %s maker=%v time=%s",
			trade.ID, trade.OrderUUID, trade.Symbol, trade.Side, trade.Price, trade.Quantity, trade.QuoteQuantity,
			trade.Fee, trade.FeeCurrency, trade.IsMaker, trade.Time)
	}

	// the windowed adapter query finds the same trades
	for symbol := range symbols {
		symbolTrades, err := ex.QueryTrades(ctx, symbol, &types.TradeQueryOptions{StartTime: &oldest})
		require.NoError(t, err)
		t.Logf("QueryTrades %s since %s: %d trades", symbol, oldest, len(symbolTrades))

		orders, err := ex.QueryClosedOrders(ctx, symbol, oldest, time.Now(), 0)
		require.NoError(t, err)
		t.Logf("QueryClosedOrders %s since %s: %d orders", symbol, oldest, len(orders))
	}
}

// TestExchange_PrivateOrderValidation sends the AddOrder requests SubmitOrder builds with
// validate=true: Kraken checks every parameter and answers with the order description, but
// does not create the order. Then it checks the error paths of a real submission and of a
// cancellation, neither of which can change the account: the order is far below the market
// and post-only, and the cancelled order id does not exist.
func TestExchange_PrivateOrderValidation(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)
	ctx := context.Background()

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market := markets["BTCUSD"]

	ticker, err := ex.QueryTicker(ctx, "BTCUSD")
	require.NoError(t, err)

	// half the bid, far from any fill, and above the minimum cost
	price := market.TruncatePrice(ticker.Buy.Div(fixedpoint.NewFromInt(2)))
	stop := market.TruncatePrice(ticker.Buy.Mul(fixedpoint.NewFromFloat(0.6)))
	qty := market.MinQuantity
	if minQty := market.MinNotional.Div(price).Mul(fixedpoint.NewFromFloat(1.1)); minQty.Compare(qty) > 0 {
		qty = market.TruncateQuantity(minQty).Add(market.StepSize)
	}

	base := types.SubmitOrder{Symbol: "BTCUSD", Market: market, Side: types.SideTypeBuy, Quantity: qty, Price: price}
	with := func(f func(o *types.SubmitOrder)) types.SubmitOrder {
		o := base
		f(&o)
		return o
	}

	cases := map[string]struct {
		order types.SubmitOrder
		descr string
	}{
		"limit": {
			order: with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeLimit }),
			descr: "buy * XBTUSD @ limit *",
		},
		"limit maker": {
			order: with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeLimitMaker }),
		},
		"limit ioc": {
			order: with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeLimit; o.TimeInForce = types.TimeInForceIOC }),
		},
		"limit fok": {
			order: with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeLimit; o.TimeInForce = types.TimeInForceFOK }),
		},
		"market": {
			order: with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeMarket; o.Price = fixedpoint.Zero }),
			descr: "buy * XBTUSD @ market",
		},
		"stop limit": {
			order: with(func(o *types.SubmitOrder) {
				o.Type = types.OrderTypeStopLimit
				o.Side = types.SideTypeSell
				o.StopPrice = stop
			}),
		},
		"stop market": {
			order: with(func(o *types.SubmitOrder) {
				o.Type = types.OrderTypeStopMarket
				o.Side = types.SideTypeSell
				o.StopPrice = stop
				o.Price = fixedpoint.Zero
			}),
		},
		"client order id uuid": {
			order: with(func(o *types.SubmitOrder) {
				o.Type = types.OrderTypeLimitMaker
				o.ClientOrderID = "6d1b345e2830b2ca8e5e1e1f4b9b8c3d"
			}),
		},
		"client order id text": {
			order: with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeLimitMaker; o.ClientOrderID = "bbgo-test-0001" }),
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			req, err := ex.newAddOrderRequest(ctx, c.order)
			require.NoError(t, err)

			resp, err := req.Validate(true).Do(ctx)
			require.NoError(t, err)
			assert.Empty(t, resp.TxID, "a validated order is not created")
			t.Logf("%s: %s", name, resp.Description.Order)
			if c.descr != "" {
				// the numbers are formatted by Kraken, e.g. 0.00006 and 24001.0
				ok, err := path.Match(c.descr, resp.Description.Order)
				require.NoError(t, err)
				assert.True(t, ok, "%q does not match %q", resp.Description.Order, c.descr)
			}
		})
	}

	t.Run("submit without funds", func(t *testing.T) {
		order := with(func(o *types.SubmitOrder) { o.Type = types.OrderTypeLimitMaker })
		// only meaningful while the account cannot afford it
		balances, err := ex.QueryAccountBalances(ctx)
		require.NoError(t, err)
		if usd, ok := balances["USD"]; ok && usd.Available.Compare(price.Mul(qty)) >= 0 {
			t.Skip("the account has enough USD for the order")
		}

		created, err := ex.SubmitOrder(ctx, order)
		require.Error(t, err)
		assert.Nil(t, created)
		t.Logf("submit error: %v", err)
		assert.Contains(t, err.Error(), "Insufficient funds")
	})

	t.Run("cancel an unknown order", func(t *testing.T) {
		err := ex.CancelOrders(ctx, types.Order{SubmitOrder: types.SubmitOrder{Symbol: "BTCUSD"}, UUID: "OAAAAA-AAAAA-AAAAAA"})
		require.Error(t, err)
		t.Logf("cancel error: %v", err)
	})

	t.Run("query an unknown order", func(t *testing.T) {
		_, err := ex.QueryOrder(ctx, types.OrderQuery{Symbol: "BTCUSD", ClientOrderID: "bbgo-none-0001"})
		require.Error(t, err)
		t.Logf("query error: %v", err)
	})
}

// TestStream_PrivateIntegration connects the private stream: token, executions and balances
// subscriptions, auth, and the balance snapshot that follows it.
func TestStream_PrivateIntegration(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)

	s := ex.NewStream().(*Stream)

	authC := make(chan struct{}, 1)
	balanceC := make(chan types.BalanceMap, 1)
	s.OnAuth(func() { authC <- struct{}{} })
	s.OnBalanceSnapshot(func(b types.BalanceMap) {
		select {
		case balanceC <- b:
		default:
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NoError(t, s.Connect(ctx))
	defer s.Close()

	select {
	case <-authC:
	case <-ctx.Done():
		t.Fatal("no auth event")
	}

	select {
	case b := <-balanceC:
		t.Logf("balance snapshot: %d currencies", len(b))
	case <-ctx.Done():
		t.Fatal("no balance snapshot")
	}

	// stays connected past a few heartbeats
	time.Sleep(3 * time.Second)
	assert.NotNil(t, s.Conn)
}

// TestExchange_PrivateOrderLifecycle creates real orders, so it needs TEST_KRAKEN_ORDER=1 on
// top of TEST_KRAKEN=1. Each order is a post-only buy of the minimum size at half the bid:
// post-only is rejected rather than taking liquidity, and the price is far from any fill.
// It checks the order on the executions channel, the open orders, the order queries, the
// amount held, and the cancellation, by order id and by client order id.
func TestExchange_PrivateOrderLifecycle(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)
	if os.Getenv("TEST_KRAKEN_ORDER") != "1" {
		t.Skip("set TEST_KRAKEN_ORDER=1 to create and cancel real orders")
	}

	symbol := os.Getenv("TEST_KRAKEN_ORDER_SYMBOL")
	if symbol == "" {
		symbol = "BTCUSDC"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market, ok := markets[symbol]
	require.True(t, ok, "no market %s", symbol)

	ticker, err := ex.QueryTicker(ctx, symbol)
	require.NoError(t, err)

	price := market.TruncatePrice(ticker.Buy.Div(fixedpoint.NewFromInt(2)))
	qty := market.MinQuantity
	if minQty := market.MinNotional.Div(price).Mul(fixedpoint.NewFromFloat(1.1)); minQty.Compare(qty) > 0 {
		qty = market.TruncateQuantity(minQty).Add(market.StepSize)
	}

	balances, err := ex.QueryAccountBalances(ctx)
	require.NoError(t, err)
	quoteBefore := balances[market.QuoteCurrency]
	require.True(t, quoteBefore.Available.Compare(price.Mul(qty).Mul(fixedpoint.NewFromInt(2))) >= 0,
		"not enough %s for two orders of %s", market.QuoteCurrency, price.Mul(qty))
	t.Logf("%s: buy %s @ %s (bid %s), %s available %s", symbol, qty, price, ticker.Buy, market.QuoteCurrency, quoteBefore.Available)

	// the private stream, recording the order updates
	s := ex.NewStream().(*Stream)
	authC := make(chan struct{}, 1)
	var mu sync.Mutex
	updates := map[string][]types.Order{}
	s.OnAuth(func() { authC <- struct{}{} })
	s.OnOrderUpdate(func(o types.Order) {
		mu.Lock()
		updates[o.UUID] = append(updates[o.UUID], o)
		mu.Unlock()
		t.Logf("order update %s %s %s %s %s qty=%s price=%s status=%s(%s) working=%v",
			o.UUID, o.ClientOrderID, o.Symbol, o.Side, o.Type, o.Quantity, o.Price, o.Status, o.OriginalStatus, o.IsWorking)
	})
	s.OnTradeUpdate(func(tr types.Trade) { t.Errorf("unexpected trade: %+v", tr) })

	require.NoError(t, s.Connect(ctx))
	defer s.Close()
	select {
	case <-authC:
	case <-ctx.Done():
		t.Fatal("no auth event")
	}

	waitStatus := func(uuid string, status types.OrderStatus) types.Order {
		var found types.Order
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, o := range updates[uuid] {
				if o.Status == status {
					found = o
					return true
				}
			}
			return false
		}, 15*time.Second, 100*time.Millisecond, "no %s update for %s", status, uuid)
		return found
	}

	submit := func(clientOrderID string) *types.Order {
		created, err := ex.SubmitOrder(ctx, types.SubmitOrder{
			ClientOrderID: clientOrderID,
			Symbol:        symbol,
			Market:        market,
			Side:          types.SideTypeBuy,
			Type:          types.OrderTypeLimitMaker,
			Quantity:      qty,
			Price:         price,
		})
		require.NoError(t, err)
		require.NotEmpty(t, created.UUID)

		// never leave an order behind, whatever fails below
		t.Cleanup(func() {
			o, err := ex.QueryOrder(context.Background(), types.OrderQuery{Symbol: symbol, OrderUUID: created.UUID})
			if err == nil && o.IsWorking {
				t.Logf("cleanup: cancelling %s", created.UUID)
				_ = ex.CancelOrders(context.Background(), *o)
			}
		})
		return created
	}

	clientOrderID := fmt.Sprintf("bbgo-%d", time.Now().Unix()%1e10)
	created := submit(clientOrderID)
	t.Logf("created %s", created.UUID)

	// the executions channel reports it, with the fields merged from the partial reports
	update := waitStatus(created.UUID, types.OrderStatusNew)
	assert.Equal(t, symbol, update.Symbol)
	assert.Equal(t, types.SideTypeBuy, update.Side)
	assert.Equal(t, types.OrderTypeLimitMaker, update.Type)
	assert.Equal(t, clientOrderID, update.ClientOrderID)
	assert.Equal(t, price.String(), update.Price.String())
	assert.Equal(t, qty.String(), update.Quantity.String())
	assert.Equal(t, hashStringID(created.UUID), update.OrderID)
	assert.True(t, update.IsWorking)

	open, err := ex.QueryOpenOrders(ctx, symbol)
	require.NoError(t, err)
	var listed *types.Order
	for i := range open {
		if open[i].UUID == created.UUID {
			listed = &open[i]
		}
	}
	require.NotNil(t, listed, "the order is in the open orders")
	assert.Equal(t, types.OrderTypeLimitMaker, listed.Type)
	assert.Equal(t, types.OrderStatusNew, listed.Status)
	assert.Equal(t, clientOrderID, listed.ClientOrderID)

	byID, err := ex.QueryOrder(ctx, types.OrderQuery{Symbol: symbol, OrderUUID: created.UUID})
	require.NoError(t, err)
	byClientID, err := ex.QueryOrder(ctx, types.OrderQuery{Symbol: symbol, ClientOrderID: clientOrderID})
	require.NoError(t, err)
	assert.Equal(t, created.UUID, byID.UUID)
	assert.Equal(t, created.UUID, byClientID.UUID)
	assert.Equal(t, price.String(), byID.Price.String())

	// the order holds its cost (and the fee) in the quote currency
	balances, err = ex.QueryAccountBalances(ctx)
	require.NoError(t, err)
	quoteHeld := balances[market.QuoteCurrency]
	t.Logf("%s held %s, available %s", market.QuoteCurrency, quoteHeld.Locked, quoteHeld.Available)
	assert.True(t, quoteHeld.Locked.Compare(price.Mul(qty)) >= 0, "the order cost is held")

	trades, err := ex.QueryOrderTrades(ctx, types.OrderQuery{Symbol: symbol, OrderUUID: created.UUID})
	require.NoError(t, err)
	assert.Empty(t, trades)

	// cancel by order id
	require.NoError(t, ex.CancelOrders(ctx, *created))
	canceled := waitStatus(created.UUID, types.OrderStatusCanceled)
	assert.Equal(t, symbol, canceled.Symbol)
	assert.False(t, canceled.IsWorking)

	after, err := ex.QueryOrder(ctx, types.OrderQuery{Symbol: symbol, OrderUUID: created.UUID})
	require.NoError(t, err)
	assert.Equal(t, types.OrderStatusCanceled, after.Status)

	// cancel by client order id
	clientOrderID2 := clientOrderID + "b"
	created2 := submit(clientOrderID2)
	waitStatus(created2.UUID, types.OrderStatusNew)
	require.NoError(t, ex.CancelOrders(ctx, types.Order{SubmitOrder: types.SubmitOrder{Symbol: symbol, ClientOrderID: clientOrderID2}}))
	waitStatus(created2.UUID, types.OrderStatusCanceled)

	// the order state of the stream is dropped once the orders are closed
	s.stateMu.Lock()
	assert.NotContains(t, s.orders, created.UUID)
	assert.NotContains(t, s.orders, created2.UUID)
	s.stateMu.Unlock()

	balances, err = ex.QueryAccountBalances(ctx)
	require.NoError(t, err)
	assert.Equal(t, quoteBefore.Available.String(), balances[market.QuoteCurrency].Available.String(), "nothing is spent")
}

// TestExchange_PrivateFill buys the minimum size of TEST_KRAKEN_ORDER_SYMBOL (default BTCUSDC)
// at market, so it spends money: it needs TEST_KRAKEN_FILL=1 on top of TEST_KRAKEN=1. It checks
// the trade on the executions channel against the order trades and the trade history over REST,
// the filled order update, and the balance snapshot that follows the balance update.
func TestExchange_PrivateFill(t *testing.T) {
	ex := getPrivateExchangeOrSkip(t)
	if os.Getenv("TEST_KRAKEN_FILL") != "1" {
		t.Skip("set TEST_KRAKEN_FILL=1 to buy the minimum size at market")
	}

	symbol := os.Getenv("TEST_KRAKEN_ORDER_SYMBOL")
	if symbol == "" {
		symbol = "BTCUSDC"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market, ok := markets[symbol]
	require.True(t, ok, "no market %s", symbol)

	ticker, err := ex.QueryTicker(ctx, symbol)
	require.NoError(t, err)

	qty := market.MinQuantity
	if minQty := market.MinNotional.Div(ticker.Sell).Mul(fixedpoint.NewFromFloat(1.1)); minQty.Compare(qty) > 0 {
		qty = market.TruncateQuantity(minQty).Add(market.StepSize)
	}

	balances, err := ex.QueryAccountBalances(ctx)
	require.NoError(t, err)
	baseBefore := balances[market.BaseCurrency].Total()
	quoteBefore := balances[market.QuoteCurrency].Total()
	t.Logf("%s: market buy %s (ask %s, about %s %s)", symbol, qty, ticker.Sell, ticker.Sell.Mul(qty), market.QuoteCurrency)

	s := ex.NewStream().(*Stream)
	authC := make(chan struct{}, 1)
	var mu sync.Mutex
	var events []string
	var streamTrades []types.Trade
	var orderUpdates []types.Order
	var snapshots []types.BalanceMap
	s.OnAuth(func() { authC <- struct{}{} })
	s.OnTradeUpdate(func(tr types.Trade) {
		mu.Lock()
		defer mu.Unlock()
		streamTrades = append(streamTrades, tr)
		events = append(events, "trade")
		t.Logf("trade update %d order=%s %s %s price=%s qty=%s quote=%s fee=%s %s maker=%v time=%s",
			tr.ID, tr.OrderUUID, tr.Symbol, tr.Side, tr.Price, tr.Quantity, tr.QuoteQuantity, tr.Fee, tr.FeeCurrency, tr.IsMaker, tr.Time)
	})
	s.OnOrderUpdate(func(o types.Order) {
		mu.Lock()
		defer mu.Unlock()
		orderUpdates = append(orderUpdates, o)
		events = append(events, "order:"+string(o.Status))
		t.Logf("order update %s %s %s %s qty=%s executed=%s avg=%s status=%s(%s)",
			o.UUID, o.Symbol, o.Side, o.Type, o.Quantity, o.ExecutedQuantity, o.AveragePrice, o.Status, o.OriginalStatus)
	})
	s.OnBalanceSnapshot(func(b types.BalanceMap) {
		mu.Lock()
		defer mu.Unlock()
		snapshots = append(snapshots, b)
	})

	require.NoError(t, s.Connect(ctx))
	defer s.Close()
	select {
	case <-authC:
	case <-ctx.Done():
		t.Fatal("no auth event")
	}

	// let the snapshot that follows auth arrive first
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(snapshots) > 0 }, 15*time.Second, 100*time.Millisecond)
	mu.Lock()
	snapshotsBefore := len(snapshots)
	mu.Unlock()

	start := time.Now()
	created, err := ex.SubmitOrder(ctx, types.SubmitOrder{
		Symbol:   symbol,
		Market:   market,
		Side:     types.SideTypeBuy,
		Type:     types.OrderTypeMarket,
		Quantity: qty,
	})
	require.NoError(t, err)
	t.Logf("created %s", created.UUID)

	var filled types.Order
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, o := range orderUpdates {
			if o.UUID == created.UUID && o.Status == types.OrderStatusFilled {
				filled = o
				return true
			}
		}
		return false
	}, 20*time.Second, 100*time.Millisecond, "no filled order update")

	mu.Lock()
	var trades []types.Trade
	for _, tr := range streamTrades {
		if tr.OrderUUID == created.UUID {
			trades = append(trades, tr)
		}
	}
	eventLog := append([]string(nil), events...)
	mu.Unlock()
	t.Logf("events: %v", eventLog)

	// the order update
	assert.Equal(t, symbol, filled.Symbol)
	assert.Equal(t, types.SideTypeBuy, filled.Side)
	assert.Equal(t, types.OrderTypeMarket, filled.Type)
	assert.Equal(t, qty.String(), filled.ExecutedQuantity.String())
	assert.True(t, filled.AveragePrice.Sign() > 0)
	assert.False(t, filled.IsWorking)

	// the trades: emitted before the filled update, adding up to the order
	require.NotEmpty(t, trades)
	// Kraken reports the trade with order_status partially_filled, even the trade that fills
	// the order, and the fill in a separate "filled" report: the events are
	// trade, PARTIALLY_FILLED, FILLED
	lastTrade, filledAt := -1, -1
	for i, e := range eventLog {
		switch e {
		case "trade":
			lastTrade = i
		case "order:" + string(types.OrderStatusFilled):
			if filledAt < 0 {
				filledAt = i
			}
		}
	}
	assert.True(t, lastTrade >= 0 && lastTrade < filledAt, "the trades precede the filled update: %v", eventLog)
	sumQty, sumQuote := fixedpoint.Zero, fixedpoint.Zero
	for _, tr := range trades {
		assert.Equal(t, symbol, tr.Symbol)
		assert.Equal(t, types.SideTypeBuy, tr.Side)
		assert.True(t, tr.IsBuyer)
		assert.False(t, tr.IsMaker, "a market order takes liquidity")
		assert.Equal(t, hashStringID(created.UUID), tr.OrderID)
		assert.NotZero(t, tr.ID)
		assert.True(t, tr.Fee.Sign() > 0)
		assert.Equal(t, market.QuoteCurrency, tr.FeeCurrency, "fciq charges the fee in the quote currency")
		assert.Equal(t, types.ExchangeKraken, tr.Exchange)
		sumQty = sumQty.Add(tr.Quantity)
		sumQuote = sumQuote.Add(tr.QuoteQuantity)
	}
	assert.Equal(t, qty.String(), sumQty.String())

	// REST agrees with the stream
	order, err := ex.QueryOrder(ctx, types.OrderQuery{Symbol: symbol, OrderUUID: created.UUID})
	require.NoError(t, err)
	assert.Equal(t, types.OrderStatusFilled, order.Status)
	assert.Equal(t, qty.String(), order.ExecutedQuantity.String())

	restTrades, err := ex.QueryOrderTrades(ctx, types.OrderQuery{Symbol: symbol, OrderUUID: created.UUID})
	require.NoError(t, err)
	require.Len(t, restTrades, len(trades))

	byID := map[uint64]types.Trade{}
	for _, tr := range restTrades {
		byID[tr.ID] = tr
	}
	for _, tr := range trades {
		rest, ok := byID[tr.ID]
		require.True(t, ok, "trade %d is in the order trades", tr.ID)
		assert.Equal(t, rest.Price.String(), tr.Price.String())
		assert.Equal(t, rest.Quantity.String(), tr.Quantity.String())
		assert.Equal(t, rest.QuoteQuantity.String(), tr.QuoteQuantity.String())
		assert.Equal(t, rest.Fee.String(), tr.Fee.String())
		assert.Equal(t, rest.FeeCurrency, tr.FeeCurrency)
		assert.Equal(t, rest.IsMaker, tr.IsMaker)
		assert.Equal(t, rest.Symbol, tr.Symbol)
		assert.Equal(t, rest.OrderUUID, tr.OrderUUID)
		assert.WithinDuration(t, rest.Time.Time(), tr.Time.Time(), time.Millisecond)
	}

	history, err := ex.QueryTrades(ctx, symbol, &types.TradeQueryOptions{StartTime: ptrTime(start.Add(-time.Minute))})
	require.NoError(t, err)
	found := 0
	for _, tr := range history {
		if _, ok := byID[tr.ID]; ok {
			found++
		}
	}
	assert.Equal(t, len(trades), found, "the trades are in the trade history")

	// the balance update triggers a REST balance snapshot with the base bought
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, b := range snapshots[snapshotsBefore:] {
			if b[market.BaseCurrency].Total().Compare(baseBefore.Add(qty)) >= 0 {
				return true
			}
		}
		return false
	}, 15*time.Second, 100*time.Millisecond, "no balance snapshot with the %s bought", market.BaseCurrency)

	balances, err = ex.QueryAccountBalances(ctx)
	require.NoError(t, err)
	fees := fixedpoint.Zero
	for _, tr := range trades {
		fees = fees.Add(tr.Fee)
	}
	t.Logf("%s %s -> %s, %s %s -> %s (cost %s + fee %s)",
		market.BaseCurrency, baseBefore, balances[market.BaseCurrency].Total(),
		market.QuoteCurrency, quoteBefore, balances[market.QuoteCurrency].Total(), sumQuote, fees)
	assert.Equal(t, baseBefore.Add(qty).String(), balances[market.BaseCurrency].Total().String(), "no fee is charged in the base currency")
	assert.Equal(t, quoteBefore.Sub(sumQuote).Sub(fees).String(), balances[market.QuoteCurrency].Total().String())
}

func ptrTime(t time.Time) *time.Time { return &t }
