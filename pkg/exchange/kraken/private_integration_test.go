package kraken

import (
	"context"
	"os"
	"path"
	"strconv"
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
