package backtest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func newLimitOrder(symbol string, side types.SideType, price, quantity float64) types.SubmitOrder {
	return types.SubmitOrder{
		Symbol:      symbol,
		Side:        side,
		Type:        types.OrderTypeLimit,
		Quantity:    fixedpoint.NewFromFloat(quantity),
		Price:       fixedpoint.NewFromFloat(price),
		TimeInForce: types.TimeInForceGTC,
	}
}

func TestSimplePriceMatching_orderUpdate(t *testing.T) {
	account := &types.Account{
		MakerFeeRate: fixedpoint.NewFromFloat(0.075 * 0.01),
		TakerFeeRate: fixedpoint.NewFromFloat(0.075 * 0.01),
	}
	account.UpdateBalances(types.BalanceMap{
		"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(10000.0)},
	})
	market := types.Market{
		Symbol:          "BTCUSDT",
		PricePrecision:  8,
		VolumePrecision: 8,
		QuoteCurrency:   "USDT",
		BaseCurrency:    "BTC",
		MinNotional:     fixedpoint.MustNewFromString("0.001"),
		MinAmount:       fixedpoint.MustNewFromString("10.0"),
		MinQuantity:     fixedpoint.MustNewFromString("0.001"),
		StepSize:        fixedpoint.MustNewFromString("0.00001"),
		TickSize:        fixedpoint.MustNewFromString("0.01"),
	}

	t1 := time.Date(2021, 7, 1, 0, 0, 0, 0, time.UTC)
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		currentTime:  t1,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(25000),
	}

	orderUpdateCnt := 0
	orderUpdateNewStatusCnt := 0
	orderUpdateFilledStatusCnt := 0
	var lastOrder types.Order
	engine.OnOrderUpdate(func(order types.Order) {
		lastOrder = order

		orderUpdateCnt++
		switch order.Status {
		case types.OrderStatusNew:
			orderUpdateNewStatusCnt++

		case types.OrderStatusFilled:
			orderUpdateFilledStatusCnt++

		}
	})

	// maker order
	_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, 24000.0, 0.1))
	assert.NoError(t, err)
	assert.Equal(t, 1, orderUpdateCnt)             // should get new status
	assert.Equal(t, 1, orderUpdateNewStatusCnt)    // should get new status
	assert.Equal(t, 0, orderUpdateFilledStatusCnt) // should get new status
	assert.Equal(t, types.OrderStatusNew, lastOrder.Status)
	assert.Equal(t, fixedpoint.NewFromFloat(0.0), lastOrder.ExecutedQuantity)

	t2 := t1.Add(time.Minute)

	// should match 25000, 24000
	k := newKLine("BTCUSDT", types.Interval1m, t2, 26000, 27000, 23000, 25000)
	engine.processKLine(k)

	assert.Equal(t, 2, orderUpdateCnt)             // should got new and filled
	assert.Equal(t, 1, orderUpdateNewStatusCnt)    // should got new status
	assert.Equal(t, 1, orderUpdateFilledStatusCnt) // should got new status
	assert.Equal(t, types.OrderStatusFilled, lastOrder.Status)
	assert.Equal(t, "0.1", lastOrder.ExecutedQuantity.String())
	assert.Equal(t, lastOrder.Quantity.String(), lastOrder.ExecutedQuantity.String())
}

func TestSimplePriceMatching_CancelOrder(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	t1 := time.Date(2021, 7, 1, 0, 0, 0, 0, time.UTC)
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		currentTime:  t1,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(30000.0),
	}

	createdOrder1, trade1, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, 20000.0, 0.1))
	assert.NoError(t, err)
	assert.Nil(t, trade1)
	assert.Len(t, engine.bidOrders, 1)
	assert.Len(t, engine.askOrders, 0)

	createdOrder2, trade2, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeSell, 40000.0, 0.1))
	assert.NoError(t, err)
	assert.Nil(t, trade2)
	assert.Len(t, engine.bidOrders, 1)
	assert.Len(t, engine.askOrders, 1)

	if assert.NotNil(t, createdOrder1) {
		retOrder, err := engine.CancelOrder(*createdOrder1)
		assert.NoError(t, err)
		assert.NotNil(t, retOrder)
		assert.Len(t, engine.bidOrders, 0)
		assert.Len(t, engine.askOrders, 1)
	}

	if assert.NotNil(t, createdOrder2) {
		retOrder, err := engine.CancelOrder(*createdOrder2)
		assert.NoError(t, err)
		assert.NotNil(t, retOrder)
		assert.Len(t, engine.bidOrders, 0)
		assert.Len(t, engine.askOrders, 0)
	}
}

func TestSimplePriceMatching_processKLine(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()

	t1 := time.Date(2021, 7, 1, 0, 0, 0, 0, time.UTC)
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		currentTime:  t1,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(30000.0),
	}

	for i := 0; i <= 5; i++ {
		var p = 20000.0 + float64(i)*1000.0
		_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, p, 0.001))
		assert.NoError(t, err)
	}

	t2 := t1.Add(time.Minute)

	// should match 25000, 24000
	k := newKLine("BTCUSDT", types.Interval1m, t2, 30000, 27000, 23000, 25000)
	assert.Equal(t, t2.Add(time.Minute-time.Millisecond), k.EndTime.Time())

	engine.processKLine(k)
	assert.Equal(t, 3, len(engine.bidOrders))
	assert.Len(t, engine.bidOrders, 3)
	assert.Equal(t, 3, len(engine.closedOrders))

	for _, o := range engine.closedOrders {
		assert.Equal(t, k.EndTime.Time(), o.UpdateTime.Time())
	}
}

func newKLine(symbol string, interval types.Interval, startTime time.Time, o, h, l, c float64) types.KLine {
	return types.KLine{
		Symbol:    symbol,
		StartTime: types.Time(startTime),
		EndTime:   types.Time(startTime.Add(interval.Duration() - time.Millisecond)),
		Interval:  interval,
		Open:      fixedpoint.NewFromFloat(o),
		High:      fixedpoint.NewFromFloat(h),
		Low:       fixedpoint.NewFromFloat(l),
		Close:     fixedpoint.NewFromFloat(c),
		Closed:    true,
	}
}

// getTestMarket returns the BTCUSDT market information
// for tests, we always use BTCUSDT
func getTestMarket() types.Market {
	market := types.Market{
		Symbol:          "BTCUSDT",
		PricePrecision:  8,
		VolumePrecision: 8,
		QuoteCurrency:   "USDT",
		BaseCurrency:    "BTC",
		MinNotional:     fixedpoint.MustNewFromString("0.001"),
		MinAmount:       fixedpoint.MustNewFromString("10.0"),
		MinQuantity:     fixedpoint.MustNewFromString("0.001"),
		StepSize:        fixedpoint.MustNewFromString("0.00001"),
		TickSize:        fixedpoint.MustNewFromString("0.01"),
	}
	return market
}

func getTestAccount() *types.Account {
	account := &types.Account{
		MakerFeeRate: fixedpoint.NewFromFloat(0.075 * 0.01),
		TakerFeeRate: fixedpoint.NewFromFloat(0.075 * 0.01),
	}
	account.UpdateBalances(types.BalanceMap{
		"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(1000000.0)},
		"BTC":  {Currency: "BTC", Available: fixedpoint.NewFromFloat(100.0)},
	})
	return account
}

func TestSimplePriceMatching_LimitBuyTakerOrder(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(19000.0),
	}

	takerOrder := types.SubmitOrder{
		Symbol:      market.Symbol,
		Side:        types.SideTypeBuy,
		Type:        types.OrderTypeLimit,
		Quantity:    fixedpoint.NewFromFloat(0.1),
		Price:       fixedpoint.NewFromFloat(20000.0),
		TimeInForce: types.TimeInForceGTC,
	}
	createdOrder, trade, err := engine.PlaceOrder(takerOrder)
	assert.NoError(t, err)
	t.Logf("created order: %+v", createdOrder)
	t.Logf("executed trade: %+v", trade)

	assert.Equal(t, "19000", trade.Price.String())
	assert.Equal(t, "19000", createdOrder.AveragePrice.String())
	assert.Equal(t, "20000", createdOrder.Price.String())

	usdt, ok := account.Balance("USDT")
	assert.True(t, ok)
	assert.True(t, usdt.Locked.IsZero())

	btc, ok := account.Balance("BTC")
	assert.True(t, ok)
	assert.True(t, btc.Locked.IsZero())
	assert.Equal(t, fixedpoint.NewFromFloat(100.0).Add(createdOrder.Quantity).String(), btc.Available.String())

	usedQuoteAmount := createdOrder.AveragePrice.Mul(createdOrder.Quantity)
	assert.Equal(t, "USDT", trade.FeeCurrency)
	assert.Equal(t, usdt.Available.String(), fixedpoint.NewFromFloat(1000000.0).Sub(usedQuoteAmount).Sub(trade.Fee).String())
}

func TestSimplePriceMatching_StopLimitOrderBuy(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(19000.0),
	}

	stopBuyOrder := types.SubmitOrder{
		Symbol:      market.Symbol,
		Side:        types.SideTypeBuy,
		Type:        types.OrderTypeStopLimit,
		Quantity:    fixedpoint.NewFromFloat(0.1),
		Price:       fixedpoint.NewFromFloat(22000.0),
		StopPrice:   fixedpoint.NewFromFloat(21000.0),
		TimeInForce: types.TimeInForceGTC,
	}
	createdOrder, trade, err := engine.PlaceOrder(stopBuyOrder)
	assert.NoError(t, err)
	assert.Nil(t, trade, "place stop order should not trigger the stop buy")
	assert.NotNil(t, createdOrder, "place stop order should not trigger the stop buy")

	// place some limit orders, so we ensure that the remaining orders are not removed.
	_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 18000, 0.01))
	assert.NoError(t, err)
	_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeSell, 32000, 0.01))
	assert.NoError(t, err)
	assert.Equal(t, 2, len(engine.bidOrders))
	assert.Equal(t, 1, len(engine.askOrders))

	closedOrders, trades := engine.buyToPrice(fixedpoint.NewFromFloat(20000.0))
	assert.Len(t, closedOrders, 0, "price change far from the price should not trigger the stop buy")
	assert.Len(t, trades, 0, "price change far from the price should not trigger the stop buy")
	assert.Equal(t, 2, len(engine.bidOrders), "bid orders should be the same")
	assert.Equal(t, 1, len(engine.askOrders), "ask orders should be the same")

	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(21001.0))
	assert.Len(t, closedOrders, 1, "should trigger the stop buy order")
	assert.Len(t, trades, 1, "should have stop order trade executed")

	assert.Equal(t, types.OrderStatusFilled, closedOrders[0].Status)
	assert.Equal(t, types.OrderTypeLimit, closedOrders[0].Type)
	assert.Equal(t, "21001", trades[0].Price.String())
	assert.Equal(t, "22000", closedOrders[0].Price.String(), "order.Price should not be adjusted")

	assert.Equal(t, fixedpoint.NewFromFloat(21001.0).String(), engine.lastPrice.String())

	stopOrder2 := types.SubmitOrder{
		Symbol:      market.Symbol,
		Side:        types.SideTypeBuy,
		Type:        types.OrderTypeStopLimit,
		Quantity:    fixedpoint.NewFromFloat(0.1),
		Price:       fixedpoint.NewFromFloat(22000.0),
		StopPrice:   fixedpoint.NewFromFloat(21000.0),
		TimeInForce: types.TimeInForceGTC,
	}
	createdOrder, trade, err = engine.PlaceOrder(stopOrder2)
	assert.NoError(t, err)
	assert.Nil(t, trade, "place stop order should not trigger the stop buy")
	assert.NotNil(t, createdOrder, "place stop order should not trigger the stop buy")
	assert.Len(t, engine.bidOrders, 2)

	closedOrders, trades = engine.sellToPrice(fixedpoint.NewFromFloat(20500.0))
	assert.Len(t, closedOrders, 1, "should trigger the stop buy order")
	assert.Len(t, trades, 1, "should have stop order trade executed")
	assert.Len(t, engine.bidOrders, 1, "should left one bid order")
}

func TestSimplePriceMatching_StopLimitOrderSell(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(22000.0),
	}

	stopSellOrder := types.SubmitOrder{
		Symbol:      market.Symbol,
		Side:        types.SideTypeSell,
		Type:        types.OrderTypeStopLimit,
		Quantity:    fixedpoint.NewFromFloat(0.1),
		Price:       fixedpoint.NewFromFloat(20000.0),
		StopPrice:   fixedpoint.NewFromFloat(21000.0),
		TimeInForce: types.TimeInForceGTC,
	}
	createdOrder, trade, err := engine.PlaceOrder(stopSellOrder)
	assert.NoError(t, err)
	assert.Nil(t, trade, "place stop order should not trigger the stop sell")
	assert.NotNil(t, createdOrder, "place stop order should not trigger the stop sell")

	// place some limit orders, so we ensure that the remaining orders are not removed.
	_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 18000, 0.01))
	assert.NoError(t, err)
	_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeSell, 32000, 0.01))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(engine.bidOrders))
	assert.Equal(t, 2, len(engine.askOrders))

	closedOrders, trades := engine.sellToPrice(fixedpoint.NewFromFloat(21500.0))
	assert.Len(t, closedOrders, 0, "price change far from the price should not trigger the stop buy")
	assert.Len(t, trades, 0, "price change far from the price should not trigger the stop buy")
	assert.Equal(t, 1, len(engine.bidOrders))
	assert.Equal(t, 2, len(engine.askOrders))

	closedOrders, trades = engine.sellToPrice(fixedpoint.NewFromFloat(20990.0))
	assert.Len(t, closedOrders, 1, "should trigger the stop sell order")
	assert.Len(t, trades, 1, "should have stop order trade executed")
	assert.Equal(t, 1, len(engine.bidOrders))
	assert.Equal(t, 1, len(engine.askOrders))

	assert.Equal(t, types.OrderStatusFilled, closedOrders[0].Status)
	assert.Equal(t, types.OrderTypeLimit, closedOrders[0].Type)
	assert.Equal(t, "20000", closedOrders[0].Price.String(), "limit order price should not be changed")
	assert.Equal(t, "20990", trades[0].Price.String())
	assert.Equal(t, "20990", engine.lastPrice.String())

	// place a stop limit sell order with a higher price than the current price
	stopOrder2 := types.SubmitOrder{
		Symbol:      market.Symbol,
		Side:        types.SideTypeSell,
		Type:        types.OrderTypeStopLimit,
		Quantity:    fixedpoint.NewFromFloat(0.1),
		Price:       fixedpoint.NewFromFloat(20000.0),
		StopPrice:   fixedpoint.NewFromFloat(21000.0),
		TimeInForce: types.TimeInForceGTC,
	}

	createdOrder, trade, err = engine.PlaceOrder(stopOrder2)
	assert.NoError(t, err)
	assert.Nil(t, trade, "place stop order should not trigger the stop sell")
	assert.NotNil(t, createdOrder, "place stop order should not trigger the stop sell")

	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(21000.0))
	if assert.Len(t, closedOrders, 1, "should trigger the stop sell order") {
		assert.Len(t, trades, 1, "should have stop order trade executed")
		assert.Equal(t, types.SideTypeSell, closedOrders[0].Side)
		assert.Equal(t, types.OrderStatusFilled, closedOrders[0].Status)
		assert.Equal(t, types.OrderTypeLimit, closedOrders[0].Type)
		assert.Equal(t, "21000", trades[0].Price.String(), "trade price should be the kline price not the order price")
		assert.Equal(t, "21000", engine.lastPrice.String(), "engine last price should be updated correctly")
	}
}

func TestSimplePriceMatching_StopMarketOrderSell(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(22000.0),
	}

	stopOrder := types.SubmitOrder{
		Symbol:      market.Symbol,
		Side:        types.SideTypeSell,
		Type:        types.OrderTypeStopMarket,
		Quantity:    fixedpoint.NewFromFloat(0.1),
		Price:       fixedpoint.NewFromFloat(20000.0),
		StopPrice:   fixedpoint.NewFromFloat(21000.0),
		TimeInForce: types.TimeInForceGTC,
	}
	createdOrder, trade, err := engine.PlaceOrder(stopOrder)
	assert.NoError(t, err)
	assert.Nil(t, trade, "place stop order should not trigger the stop sell")
	assert.NotNil(t, createdOrder, "place stop order should not trigger the stop sell")

	closedOrders, trades := engine.sellToPrice(fixedpoint.NewFromFloat(21500.0))
	assert.Len(t, closedOrders, 0, "price change far from the price should not trigger the stop buy")
	assert.Len(t, trades, 0, "price change far from the price should not trigger the stop buy")

	closedOrders, trades = engine.sellToPrice(fixedpoint.NewFromFloat(20990.0))
	assert.Len(t, closedOrders, 1, "should trigger the stop sell order")
	assert.Len(t, trades, 1, "should have stop order trade executed")

	assert.Equal(t, types.OrderStatusFilled, closedOrders[0].Status)
	assert.Equal(t, types.OrderTypeMarket, closedOrders[0].Type)
	assert.Equal(t, fixedpoint.NewFromFloat(20990.0), trades[0].Price, "trade price should be adjusted to the last price")
}

func TestSimplePriceMatching_PlaceLimitOrder(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
	}

	for i := 0; i < 5; i++ {
		_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, 8000.0-float64(i), 1.0))
		assert.NoError(t, err)
	}
	assert.Len(t, engine.bidOrders, 5)
	assert.Len(t, engine.askOrders, 0)

	for i := 0; i < 5; i++ {
		_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeSell, 9000.0+float64(i), 1.0))
		assert.NoError(t, err)
	}
	assert.Len(t, engine.bidOrders, 5)
	assert.Len(t, engine.askOrders, 5)

	closedOrders, trades := engine.sellToPrice(fixedpoint.NewFromFloat(8100.0))
	assert.Len(t, closedOrders, 0)
	assert.Len(t, trades, 0)

	closedOrders, trades = engine.sellToPrice(fixedpoint.NewFromFloat(8000.0))
	assert.Len(t, closedOrders, 1)
	assert.Len(t, trades, 1)
	for _, trade := range trades {
		assert.True(t, trade.IsBuyer)
	}

	for _, o := range closedOrders {
		assert.Equal(t, types.SideTypeBuy, o.Side)
	}

	closedOrders, trades = engine.sellToPrice(fixedpoint.NewFromFloat(7000.0))
	assert.Len(t, closedOrders, 4)
	assert.Len(t, trades, 4)

	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(8900.0))
	assert.Len(t, closedOrders, 0)
	assert.Len(t, trades, 0)

	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(9000.0))
	assert.Len(t, closedOrders, 1)
	assert.Len(t, trades, 1)
	for _, o := range closedOrders {
		assert.Equal(t, types.SideTypeSell, o.Side)
	}
	for _, trade := range trades {
		assert.Equal(t, types.SideTypeSell, trade.Side)
	}

	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(9500.0))
	assert.Len(t, closedOrders, 4)
	assert.Len(t, trades, 4)
}

func TestSimplePriceMatching_PessimisticMakerFill_RestingLimitTouchDoesNotFill(t *testing.T) {
	account := getTestAccount()
	account.MakerFeeRate = fixedpoint.MustNewFromString("0.05%")
	account.TakerFeeRate = fixedpoint.MustNewFromString("0.10%")
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:              account,
		Market:               market,
		closedOrders:         make(map[uint64]types.Order),
		pessimisticMakerFill: true,
	}

	_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, 8000.0, 1.0))
	assert.NoError(t, err)
	closedOrders, trades := engine.sellToPrice(fixedpoint.NewFromFloat(8000.0))
	assert.Len(t, closedOrders, 0)
	assert.Len(t, trades, 0)
	assert.Len(t, engine.bidOrders, 1)

	closedOrders, trades = engine.sellToPrice(fixedpoint.NewFromFloat(7999.99))
	assert.Len(t, closedOrders, 1)
	if assert.Len(t, trades, 1) {
		assert.Equal(t, "8000", trades[0].Price.String())
		assert.True(t, trades[0].IsMaker)
		assert.Equal(t, fixedpoint.MustNewFromString("4").String(), trades[0].Fee.String())
	}

	_, _, err = engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeSell, 9000.0, 1.0))
	assert.NoError(t, err)
	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(9000.0))
	assert.Len(t, closedOrders, 0)
	assert.Len(t, trades, 0)
	assert.Len(t, engine.askOrders, 1)

	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(9000.01))
	assert.Len(t, closedOrders, 1)
	if assert.Len(t, trades, 1) {
		assert.Equal(t, "9000", trades[0].Price.String())
		assert.True(t, trades[0].IsMaker)
		assert.Equal(t, fixedpoint.MustNewFromString("4.5").String(), trades[0].Fee.String())
	}
}

func TestSimplePriceMatching_DefaultMakerFillLimitTouchFills(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
	}

	_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, 8000.0, 1.0))
	assert.NoError(t, err)
	closedOrders, trades := engine.sellToPrice(fixedpoint.NewFromFloat(8000.0))
	assert.Len(t, closedOrders, 1)
	assert.Len(t, trades, 1)

	_, _, err = engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeSell, 9000.0, 1.0))
	assert.NoError(t, err)
	closedOrders, trades = engine.buyToPrice(fixedpoint.NewFromFloat(9000.0))
	assert.Len(t, closedOrders, 1)
	assert.Len(t, trades, 1)
}

func TestSimplePriceMatching_LimitTakerOrder(t *testing.T) {
	account := getTestAccount()
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      account,
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(20000.0),
	}

	closedOrder, trade, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeBuy, 21000.0, 1.0))
	assert.NoError(t, err)
	if assert.NotNil(t, closedOrder) {
		if assert.NotNil(t, trade) {
			assert.Equal(t, "20000", trade.Price.String())
			assert.False(t, trade.IsMaker, "should be taker")
		}
	}

	closedOrder, trade, err = engine.PlaceOrder(newLimitOrder("BTCUSDT", types.SideTypeSell, 19000.0, 1.0))
	assert.NoError(t, err)
	if assert.NotNil(t, closedOrder) {
		assert.Equal(t, "19000", closedOrder.Price.String())
		if assert.NotNil(t, trade) {
			assert.Equal(t, "20000", trade.Price.String())
			assert.False(t, trade.IsMaker, "should be taker")
		}
	}
}

func TestSimplePriceMatching_expireOrdersOnGap(t *testing.T) {
	market := getTestMarket()
	t1 := time.Date(2021, 7, 1, 13, 44, 0, 0, time.UTC)

	newKLine := func(start time.Time, price float64) types.KLine {
		p := fixedpoint.NewFromFloat(price)
		return types.KLine{
			Symbol:    market.Symbol,
			Interval:  types.Interval1m,
			StartTime: types.Time(start),
			EndTime:   types.Time(start.Add(time.Minute - time.Millisecond)),
			Open:      p, High: p, Low: p, Close: p,
		}
	}

	run := func(expireOrdersOnGap time.Duration, nextStart time.Time) (*SimplePriceMatching, []types.Order) {
		engine := &SimplePriceMatching{
			account:           getTestAccount(),
			Market:            market,
			currentTime:       t1,
			closedOrders:      make(map[uint64]types.Order),
			lastPrice:         fixedpoint.NewFromFloat(30000.0),
			expireOrdersOnGap: expireOrdersOnGap,
		}

		var canceled []types.Order
		engine.OnOrderUpdate(func(order types.Order) {
			if order.Status == types.OrderStatusCanceled {
				canceled = append(canceled, order)
			}
		})

		engine.processKLine(newKLine(t1, 30000.0))

		_, _, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
		assert.NoError(t, err)
		_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeSell, 31000.0, 1.0))
		assert.NoError(t, err)

		// the next kline opens through both limit prices
		engine.processKLine(newKLine(nextStart, 28000.0))
		return engine, canceled
	}

	t.Run("disabled by default, resting orders are matched across the gap", func(t *testing.T) {
		engine, canceled := run(0, t1.Add(76*time.Minute))
		assert.Empty(t, canceled)
		assert.Empty(t, engine.bidOrders, "the buy order should be filled by the gap down")
		assert.Len(t, engine.askOrders, 1)
	})

	t.Run("orders are canceled and balances unlocked when the gap exceeds the duration", func(t *testing.T) {
		engine, canceled := run(15*time.Minute, t1.Add(76*time.Minute))
		assert.Len(t, canceled, 2)
		assert.Empty(t, engine.bidOrders)
		assert.Empty(t, engine.askOrders)

		// the expired orders can still be queried
		for _, o := range canceled {
			queried, ok := engine.getOrder(o.OrderID)
			assert.True(t, ok)
			assert.Equal(t, types.OrderStatusCanceled, queried.Status)
		}

		balances := engine.account.Balances()
		assert.Equal(t, "1000000", balances["USDT"].Available.String())
		assert.Equal(t, "0", balances["USDT"].Locked.String())
		assert.Equal(t, "100", balances["BTC"].Available.String())
		assert.Equal(t, "0", balances["BTC"].Locked.String())
	})

	t.Run("consecutive klines do not expire orders", func(t *testing.T) {
		engine, canceled := run(15*time.Minute, t1.Add(time.Minute))
		assert.Empty(t, canceled)
		assert.Empty(t, engine.bidOrders, "the buy order should be filled")
		assert.Len(t, engine.askOrders, 1)
	})
}

func TestSimplePriceMatching_CancelStopMarketBuyUnlocksBalance(t *testing.T) {
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      getTestAccount(),
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(30000.0),
	}

	order, trade, err := engine.PlaceOrder(types.SubmitOrder{
		Symbol:    market.Symbol,
		Side:      types.SideTypeBuy,
		Type:      types.OrderTypeStopMarket,
		Quantity:  fixedpoint.NewFromFloat(1.0),
		StopPrice: fixedpoint.NewFromFloat(31000.0),
	})
	assert.NoError(t, err)
	assert.Nil(t, trade)
	assert.Equal(t, "31000", engine.account.Balances()["USDT"].Locked.String())

	_, err = engine.CancelOrder(*order)
	assert.NoError(t, err)
	assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
	assert.Equal(t, "1000000", engine.account.Balances()["USDT"].Available.String())
}

func TestSimplePriceMatching_expireOrdersOnGapBoundary(t *testing.T) {
	market := getTestMarket()
	t1 := time.Date(2021, 7, 1, 13, 44, 0, 0, time.UTC)
	lastEnd := t1.Add(time.Minute - time.Millisecond)

	newKLine := func(start time.Time) types.KLine {
		p := fixedpoint.NewFromFloat(30000.0)
		return types.KLine{
			Symbol: market.Symbol, Interval: types.Interval1m,
			StartTime: types.Time(start), EndTime: types.Time(start.Add(time.Minute - time.Millisecond)),
			Open: p, High: p, Low: p, Close: p,
		}
	}

	run := func(nextStart time.Time) int {
		engine := &SimplePriceMatching{
			account:           getTestAccount(),
			Market:            market,
			closedOrders:      make(map[uint64]types.Order),
			lastPrice:         fixedpoint.NewFromFloat(30000.0),
			expireOrdersOnGap: 15 * time.Minute,
		}
		engine.processKLine(newKLine(t1))
		_, _, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
		assert.NoError(t, err)
		engine.processKLine(newKLine(nextStart))
		return len(engine.bidOrders)
	}

	// the gap is measured from the end of the previous kline to the start of the next one
	assert.Equal(t, 1, run(lastEnd.Add(15*time.Minute)), "a gap equal to the duration keeps the order")
	assert.Equal(t, 0, run(lastEnd.Add(15*time.Minute+time.Millisecond)), "a gap longer than the duration expires the order")
}

func TestSimplePriceMatching_expireOrdersOnGapFirstKLine(t *testing.T) {
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:           getTestAccount(),
		Market:            market,
		closedOrders:      make(map[uint64]types.Order),
		lastPrice:         fixedpoint.NewFromFloat(30000.0),
		expireOrdersOnGap: 15 * time.Minute,
	}

	// no kline was processed yet, so there is no gap to measure
	_, _, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
	assert.NoError(t, err)

	p := fixedpoint.NewFromFloat(30000.0)
	start := time.Date(2021, 7, 1, 8, 45, 0, 0, time.UTC)
	engine.processKLine(types.KLine{
		Symbol: market.Symbol, Interval: types.Interval1m,
		StartTime: types.Time(start), EndTime: types.Time(start.Add(time.Minute - time.Millisecond)),
		Open: p, High: p, Low: p, Close: p,
	})
	assert.Len(t, engine.bidOrders, 1)
}

func TestSimplePriceMatching_expireOrdersOnGapStopOrders(t *testing.T) {
	market := getTestMarket()
	t1 := time.Date(2021, 7, 1, 13, 44, 0, 0, time.UTC)
	newKLine := func(start time.Time, low, high float64) types.KLine {
		return types.KLine{
			Symbol: market.Symbol, Interval: types.Interval1m,
			StartTime: types.Time(start), EndTime: types.Time(start.Add(time.Minute - time.Millisecond)),
			Open: fixedpoint.NewFromFloat(low), Low: fixedpoint.NewFromFloat(low),
			High: fixedpoint.NewFromFloat(high), Close: fixedpoint.NewFromFloat(high),
		}
	}

	engine := &SimplePriceMatching{
		account:           getTestAccount(),
		Market:            market,
		closedOrders:      make(map[uint64]types.Order),
		lastPrice:         fixedpoint.NewFromFloat(30000.0),
		expireOrdersOnGap: 15 * time.Minute,
	}
	var trades []types.Trade
	engine.OnTradeUpdate(func(trade types.Trade) { trades = append(trades, trade) })

	engine.processKLine(newKLine(t1, 30000.0, 30000.0))

	_, _, err := engine.PlaceOrder(types.SubmitOrder{
		Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeStopMarket,
		Quantity: fixedpoint.NewFromFloat(1.0), StopPrice: fixedpoint.NewFromFloat(31000.0),
	})
	assert.NoError(t, err)
	_, _, err = engine.PlaceOrder(types.SubmitOrder{
		Symbol: market.Symbol, Side: types.SideTypeSell, Type: types.OrderTypeStopLimit,
		Quantity: fixedpoint.NewFromFloat(1.0), StopPrice: fixedpoint.NewFromFloat(29000.0), Price: fixedpoint.NewFromFloat(28900.0),
		TimeInForce: types.TimeInForceGTC,
	})
	assert.NoError(t, err)
	assert.Len(t, engine.bidOrders, 1)
	assert.Len(t, engine.askOrders, 1)

	// the kline after the gap crosses both stop prices
	engine.processKLine(newKLine(t1.Add(76*time.Minute), 28000.0, 32000.0))

	assert.Empty(t, trades)
	assert.Empty(t, engine.bidOrders)
	assert.Empty(t, engine.askOrders)
	balances := engine.account.Balances()
	assert.Equal(t, "0", balances["USDT"].Locked.String())
	assert.Equal(t, "1000000", balances["USDT"].Available.String())
	assert.Equal(t, "0", balances["BTC"].Locked.String())
	assert.Equal(t, "100", balances["BTC"].Available.String())
}

func TestSimplePriceMatching_CancelStopLimitBuyUnlocksBalance(t *testing.T) {
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:      getTestAccount(),
		Market:       market,
		closedOrders: make(map[uint64]types.Order),
		lastPrice:    fixedpoint.NewFromFloat(30000.0),
	}

	// a stop limit order is locked by its limit price, not by its stop price
	order, trade, err := engine.PlaceOrder(types.SubmitOrder{
		Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeStopLimit,
		Quantity: fixedpoint.NewFromFloat(1.0), StopPrice: fixedpoint.NewFromFloat(31000.0), Price: fixedpoint.NewFromFloat(31500.0),
		TimeInForce: types.TimeInForceGTC,
	})
	assert.NoError(t, err)
	assert.Nil(t, trade)
	assert.Equal(t, "31500", engine.account.Balances()["USDT"].Locked.String())

	_, err = engine.CancelOrder(*order)
	assert.NoError(t, err)
	assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
	assert.Equal(t, "1000000", engine.account.Balances()["USDT"].Available.String())
}

func TestExchange_expireOrdersOnGapConfig(t *testing.T) {
	market := getTestMarket()
	gap := types.Duration(15 * time.Minute)
	newExchange := func(account bbgo.BacktestAccount) *Exchange {
		return &Exchange{
			sourceName:    types.ExchangeBinance,
			account:       getTestAccount(),
			config:        &bbgo.Backtest{Accounts: map[string]bbgo.BacktestAccount{"binance": account}},
			matchingBooks: make(map[string]*SimplePriceMatching),
		}
	}

	e := newExchange(bbgo.BacktestAccount{ExpireOrdersOnGap: &gap})
	e._addMatchingBook(market.Symbol, market)
	assert.Equal(t, 15*time.Minute, e.matchingBooks[market.Symbol].expireOrdersOnGap)

	e = newExchange(bbgo.BacktestAccount{})
	e._addMatchingBook(market.Symbol, market)
	assert.Equal(t, time.Duration(0), e.matchingBooks[market.Symbol].expireOrdersOnGap)

	// a negative duration is rejected before the markets are loaded, so no exchange is needed
	negative := types.Duration(-time.Minute)
	ex, err := NewExchange(types.ExchangeBinance, nil, nil, &bbgo.Backtest{
		Accounts: map[string]bbgo.BacktestAccount{"binance": {ExpireOrdersOnGap: &negative}},
	})
	assert.Error(t, err)
	assert.Nil(t, ex)
}

func TestSimplePriceMatching_expireOrdersOnGapQueryableInCallback(t *testing.T) {
	market := getTestMarket()
	t1 := time.Date(2021, 7, 1, 13, 44, 0, 0, time.UTC)
	p := fixedpoint.NewFromFloat(30000.0)
	newKLine := func(start time.Time) types.KLine {
		return types.KLine{
			Symbol: market.Symbol, Interval: types.Interval1m,
			StartTime: types.Time(start), EndTime: types.Time(start.Add(time.Minute - time.Millisecond)),
			Open: p, High: p, Low: p, Close: p,
		}
	}

	engine := &SimplePriceMatching{
		account:           getTestAccount(),
		Market:            market,
		closedOrders:      make(map[uint64]types.Order),
		lastPrice:         p,
		expireOrdersOnGap: 15 * time.Minute,
	}
	engine.processKLine(newKLine(t1))

	order, _, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
	assert.NoError(t, err)

	queried := 0
	engine.OnOrderUpdate(func(o types.Order) {
		if o.Status != types.OrderStatusCanceled {
			return
		}
		got, ok := engine.getOrder(o.OrderID)
		assert.True(t, ok)
		assert.Equal(t, types.OrderStatusCanceled, got.Status)
		queried++
	})

	engine.processKLine(newKLine(t1.Add(76 * time.Minute)))
	assert.Equal(t, 1, queried)

	// a failed unlock is a balance inconsistency, it must not be swallowed
	order, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
	assert.NoError(t, err)
	assert.NoError(t, engine.account.UseLockedBalance("USDT", order.Price.Mul(order.Quantity)))
	assert.Panics(t, func() { engine.processKLine(newKLine(t1.Add(200 * time.Minute))) })
}

func TestSimplePriceMatching_expireOrdersOnGapZeroDisabled(t *testing.T) {
	market := getTestMarket()
	zero := types.Duration(0)
	e := &Exchange{
		sourceName:    types.ExchangeBinance,
		account:       getTestAccount(),
		config:        &bbgo.Backtest{Accounts: map[string]bbgo.BacktestAccount{"binance": {ExpireOrdersOnGap: &zero}}},
		matchingBooks: make(map[string]*SimplePriceMatching),
	}
	e._addMatchingBook(market.Symbol, market)
	engine := e.matchingBooks[market.Symbol]

	t1 := time.Date(2021, 7, 1, 13, 44, 0, 0, time.UTC)
	p := fixedpoint.NewFromFloat(30000.0)
	for _, start := range []time.Time{t1, t1.Add(76 * time.Minute)} {
		if start != t1 {
			_, _, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
			assert.NoError(t, err)
		}
		engine.processKLine(types.KLine{
			Symbol: market.Symbol, Interval: types.Interval1m,
			StartTime: types.Time(start), EndTime: types.Time(start.Add(time.Minute - time.Millisecond)),
			Open: p, High: p, Low: p, Close: p,
		})
	}
	assert.Len(t, engine.bidOrders, 1)
}

func TestSimplePriceMatching_CancelStopMarketBuyUnlocksFeeReserve(t *testing.T) {
	market := getTestMarket()
	engine := &SimplePriceMatching{
		account:         getTestAccount(),
		Market:          market,
		closedOrders:    make(map[uint64]types.Order),
		lastPrice:       fixedpoint.NewFromFloat(30000.0),
		takerFeePerUnit: fixedpoint.NewFromFloat(5.0),
	}

	order, _, err := engine.PlaceOrder(types.SubmitOrder{
		Symbol:    market.Symbol,
		Side:      types.SideTypeBuy,
		Type:      types.OrderTypeStopMarket,
		Quantity:  fixedpoint.NewFromFloat(1.0),
		StopPrice: fixedpoint.NewFromFloat(31000.0),
	})
	assert.NoError(t, err)
	assert.Equal(t, "31005", engine.account.Balances()["USDT"].Locked.String())

	_, err = engine.CancelOrder(*order)
	assert.NoError(t, err)
	assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
	assert.Equal(t, "1000000", engine.account.Balances()["USDT"].Available.String())
}

func TestSimplePriceMatching_stopMarketBuyFillsAwayFromStopPrice(t *testing.T) {
	market := getTestMarket()
	newEngine := func(usdt, lastPrice float64) *SimplePriceMatching {
		account := &types.Account{}
		account.UpdateBalances(types.BalanceMap{
			"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(usdt)},
		})
		return &SimplePriceMatching{
			account:         account,
			Market:          market,
			closedOrders:    make(map[uint64]types.Order),
			lastPrice:       fixedpoint.NewFromFloat(lastPrice),
			feeModeFunction: feeModeFunctionQuote,
			takerFeePerUnit: fixedpoint.NewFromFloat(5.0),
		}
	}
	stopBuy := types.SubmitOrder{
		Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeStopMarket,
		Quantity: fixedpoint.NewFromFloat(1.0), StopPrice: fixedpoint.NewFromFloat(31000.0),
	}
	usdt := func(engine *SimplePriceMatching) types.Balance { return engine.account.Balances()["USDT"] }

	t.Run("a fill above the stop price locks the difference", func(t *testing.T) {
		engine := newEngine(100000.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		if assert.Len(t, trades, 1) {
			assert.Equal(t, "31500", trades[0].Price.String())
		}
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "68495", usdt(engine).Available.String())
	})

	t.Run("a fill above the stop price does not use the lock of another order", func(t *testing.T) {
		engine := newEngine(100000.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)
		_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
		assert.NoError(t, err)

		engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Equal(t, "29005", usdt(engine).Locked.String())
	})

	t.Run("a fill the balance can not pay for rejects the order", func(t *testing.T) {
		engine := newEngine(31100.0, 30000.0)
		order, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		var rejected []types.Order
		engine.OnOrderUpdate(func(o types.Order) {
			if o.Status == types.OrderStatusRejected {
				rejected = append(rejected, o)
			}
		})

		closedOrders, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Empty(t, closedOrders)
		assert.Empty(t, trades)
		assert.Len(t, rejected, 1)
		assert.Empty(t, engine.bidOrders)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "31100", usdt(engine).Available.String())

		got, ok := engine.getOrder(order.OrderID)
		assert.True(t, ok)
		assert.Equal(t, types.OrderStatusRejected, got.Status)
	})

	t.Run("the exact balance for the triggered price fills", func(t *testing.T) {
		engine := newEngine(31505.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "0", usdt(engine).Available.String())
	})

	t.Run("a fractional quantity locks the difference of the truncated notionals", func(t *testing.T) {
		engine := newEngine(100000.0, 30000.0)
		engine.takerFeePerUnit = fixedpoint.Zero
		order := stopBuy
		order.Quantity = fixedpoint.MustNewFromString("0.00154")
		_, _, err := engine.PlaceOrder(order)
		assert.NoError(t, err)

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
	})

	t.Run("two triggered orders, the second one is rejected and can not be canceled again", func(t *testing.T) {
		// 2 * (31000 + 5) locked, 500 left: enough for the difference of one order only
		engine := newEngine(62510.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)
		second, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		engine.OnOrderUpdate(func(o types.Order) {
			if o.Status != types.OrderStatusRejected {
				return
			}
			got, ok := engine.getOrder(o.OrderID)
			assert.True(t, ok)
			assert.Equal(t, types.OrderStatusRejected, got.Status)
			assert.False(t, got.IsWorking)
			assert.Empty(t, engine.bidOrders)
		})

		closedOrders, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Len(t, closedOrders, 1)
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		// 62510 - 31500 - 5
		assert.Equal(t, "31005", usdt(engine).Available.String())

		got, ok := engine.getOrder(second.OrderID)
		assert.True(t, ok)
		assert.Equal(t, types.OrderStatusRejected, got.Status)

		_, err = engine.CancelOrder(*second)
		assert.Error(t, err)
		assert.Equal(t, "31005", usdt(engine).Available.String())
	})

	t.Run("a rejected order releases its balance for a later triggered order", func(t *testing.T) {
		// big: 10 * (31000 + 5) locked, small: 31005 locked, 300 left
		engine := newEngine(341360.0, 30000.0)
		big := stopBuy
		big.Quantity = fixedpoint.NewFromFloat(10.0)
		bigOrder, _, err := engine.PlaceOrder(big)
		assert.NoError(t, err)
		_, _, err = engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		closedOrders, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Len(t, closedOrders, 1)
		if assert.Len(t, trades, 1) {
			assert.Equal(t, "1", trades[0].Quantity.String())
		}
		got, ok := engine.getOrder(bigOrder.OrderID)
		assert.True(t, ok)
		assert.Equal(t, types.OrderStatusRejected, got.Status)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		// 341360 - 31500 - 5
		assert.Equal(t, "309855", usdt(engine).Available.String())
	})

	t.Run("a rejected order is not triggered again by the same kline", func(t *testing.T) {
		engine := newEngine(31100.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		rejected := 0
		engine.OnOrderUpdate(func(o types.Order) {
			if o.Status == types.OrderStatusRejected {
				rejected++
			}
		})

		start := time.Date(2021, 7, 1, 0, 0, 0, 0, time.UTC)
		engine.processKLine(types.KLine{
			Symbol: market.Symbol, Interval: types.Interval1m,
			StartTime: types.Time(start), EndTime: types.Time(start.Add(time.Minute - time.Millisecond)),
			Open:  fixedpoint.NewFromFloat(31500.0),
			High:  fixedpoint.NewFromFloat(32000.0),
			Low:   fixedpoint.NewFromFloat(30500.0),
			Close: fixedpoint.NewFromFloat(31800.0),
		})
		assert.Equal(t, 1, rejected)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "31100", usdt(engine).Available.String())
	})

	t.Run("a rejected fractional quantity unlocks exactly what was locked", func(t *testing.T) {
		// 0.00154 * 31000 = 47.74 plus the maker fee reserve, not enough for 0.00154 * 31500 = 48.51
		engine := newEngine(48.0, 30000.0)
		engine.makerFeePerUnit = fixedpoint.NewFromFloat(7.0)
		order := stopBuy
		order.Quantity = fixedpoint.MustNewFromString("0.00154")
		_, _, err := engine.PlaceOrder(order)
		assert.NoError(t, err)

		closedOrders, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Empty(t, closedOrders)
		assert.Empty(t, trades)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "48", usdt(engine).Available.String())
	})

	t.Run("a fill at the stop price keeps the lock as it is", func(t *testing.T) {
		engine := newEngine(100000.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31000.0))
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "68995", usdt(engine).Available.String())
	})

	t.Run("a rejected order keeps the lock of another order", func(t *testing.T) {
		// stop buy: 31005 locked, limit buy: 29005 locked, 100 left
		engine := newEngine(60110.0, 30000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)
		_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 29000.0, 1.0))
		assert.NoError(t, err)

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Empty(t, trades)
		assert.Len(t, engine.bidOrders, 1)
		assert.Equal(t, "29005", usdt(engine).Locked.String())
		assert.Equal(t, "31105", usdt(engine).Available.String())
	})

	t.Run("a fractional quantity filled below the stop price leaves nothing locked", func(t *testing.T) {
		engine := newEngine(100000.0, 32000.0)
		order := stopBuy
		order.Quantity = fixedpoint.MustNewFromString("0.00154")
		_, _, err := engine.PlaceOrder(order)
		assert.NoError(t, err)

		_, trades := engine.sellToPrice(fixedpoint.NewFromFloat(30500.0))
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
	})

	t.Run("every rejected order is queryable from the first update callback", func(t *testing.T) {
		engine := newEngine(62100.0, 30000.0)
		first, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)
		second, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		updates := 0
		engine.OnOrderUpdate(func(o types.Order) {
			updates++
			for _, id := range []uint64{first.OrderID, second.OrderID} {
				got, ok := engine.getOrder(id)
				assert.True(t, ok)
				assert.Equal(t, types.OrderStatusRejected, got.Status)
			}
		})

		// even the balance of both orders can not pay for one fill at this price
		engine.buyToPrice(fixedpoint.NewFromFloat(70000.0))
		assert.Equal(t, 2, updates)
		assert.Equal(t, "0", usdt(engine).Locked.String())
	})

	t.Run("a fill above the stop price with a higher maker fee reserve leaves nothing locked", func(t *testing.T) {
		engine := newEngine(100000.0, 30000.0)
		engine.makerFeePerUnit = fixedpoint.NewFromFloat(7.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)
		assert.Equal(t, "31007", usdt(engine).Locked.String())

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "68495", usdt(engine).Available.String())
	})

	t.Run("a fill below the stop price with no spare balance still fills", func(t *testing.T) {
		engine := newEngine(31005.0, 32000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)
		assert.Equal(t, "0", usdt(engine).Available.String())

		_, trades := engine.sellToPrice(fixedpoint.NewFromFloat(30500.0))
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "500", usdt(engine).Available.String())
	})

	t.Run("a rejected order is queryable from the fill update of the same price move", func(t *testing.T) {
		// big: 10 * (31000 + 5) locked and rejected, small: 31005 locked and filled
		engine := newEngine(341360.0, 30000.0)
		big := stopBuy
		big.Quantity = fixedpoint.NewFromFloat(10.0)
		bigOrder, _, err := engine.PlaceOrder(big)
		assert.NoError(t, err)
		_, _, err = engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		var statuses []types.OrderStatus
		engine.OnOrderUpdate(func(o types.Order) {
			statuses = append(statuses, o.Status)
			got, ok := engine.getOrder(bigOrder.OrderID)
			assert.True(t, ok)
			assert.Equal(t, types.OrderStatusRejected, got.Status)
		})

		engine.buyToPrice(fixedpoint.NewFromFloat(31500.0))
		assert.Equal(t, []types.OrderStatus{types.OrderStatusFilled, types.OrderStatusRejected}, statuses)
	})

	t.Run("a fill below the stop price unlocks the difference", func(t *testing.T) {
		engine := newEngine(100000.0, 32000.0)
		_, _, err := engine.PlaceOrder(stopBuy)
		assert.NoError(t, err)

		_, trades := engine.sellToPrice(fixedpoint.NewFromFloat(30500.0))
		if assert.Len(t, trades, 1) {
			assert.Equal(t, "30500", trades[0].Price.String())
		}
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "69495", usdt(engine).Available.String())
	})
}

func TestSimplePriceMatching_stopMarketBuySettlesExactlyWithManyDecimals(t *testing.T) {
	market := getTestMarket()
	market.PricePrecision = 8
	market.VolumePrecision = 8
	market.TickSize = fixedpoint.MustNewFromString("0.00000001")
	market.StepSize = fixedpoint.MustNewFromString("0.00000001")
	market.MinQuantity = fixedpoint.MustNewFromString("0.00000001")
	market.MinNotional = fixedpoint.Zero

	for _, c := range []struct{ quantity, stopPrice, lastPrice, fillPrice string }{
		{"1.96491733", "9.67621736", "10", "0.73025718"},
		{"1.44024005", "6.05973254", "6", "12.81640898"},
	} {
		account := &types.Account{}
		account.UpdateBalances(types.BalanceMap{
			"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(1000.0)},
		})
		engine := &SimplePriceMatching{
			account:         account,
			Market:          market,
			closedOrders:    make(map[uint64]types.Order),
			lastPrice:       fixedpoint.MustNewFromString(c.lastPrice),
			feeModeFunction: feeModeFunctionQuote,
		}
		_, _, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeStopMarket,
			Quantity: fixedpoint.MustNewFromString(c.quantity), StopPrice: fixedpoint.MustNewFromString(c.stopPrice),
		})
		assert.NoError(t, err)

		fillPrice := fixedpoint.MustNewFromString(c.fillPrice)
		var trades []types.Trade
		assert.NotPanics(t, func() {
			if fillPrice.Compare(engine.lastPrice) > 0 {
				_, trades = engine.buyToPrice(fillPrice)
			} else {
				_, trades = engine.sellToPrice(fillPrice)
			}
		})
		assert.Len(t, trades, 1)
		assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
	}
}

// a kline whose open equals its close still travels to its low and to its high
func TestSimplePriceMatching_processKLine_openEqualsClose(t *testing.T) {
	t1 := time.Date(2021, 7, 1, 0, 0, 0, 0, time.UTC)
	newEngine := func() (*SimplePriceMatching, *[]types.Trade) {
		engine := &SimplePriceMatching{
			account:      getTestAccount(),
			Market:       getTestMarket(),
			currentTime:  t1,
			closedOrders: make(map[uint64]types.Order),
			lastPrice:    fixedpoint.NewFromFloat(30000.0),
		}
		var trades []types.Trade
		engine.OnTradeUpdate(func(trade types.Trade) { trades = append(trades, trade) })
		return engine, &trades
	}
	place := func(t *testing.T, engine *SimplePriceMatching, side types.SideType, price float64) {
		_, _, err := engine.PlaceOrder(newLimitOrder("BTCUSDT", side, price, 0.001))
		assert.NoError(t, err)
	}
	kline := func(h, l float64) types.KLine {
		return newKLine("BTCUSDT", types.Interval1m, t1.Add(time.Minute), 30000, h, l, 30000)
	}
	sides := func(trades []types.Trade) (out []string) {
		for _, trade := range trades {
			out = append(out, string(trade.Side)+" "+trade.Price.String())
		}
		return out
	}

	t.Run("the low fills a resting buy", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		place(t, engine, types.SideTypeSell, 30500)
		k := kline(30000, 29400)
		engine.processKLine(k)
		if assert.Equal(t, []string{"BUY 29500"}, sides(*trades)) {
			assert.Equal(t, k.EndTime.Time(), (*trades)[0].Time.Time())
		}
		assert.Len(t, engine.askOrders, 1)
		assert.Equal(t, "30000", engine.lastPrice.String())
	})

	t.Run("the high fills a resting sell", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		place(t, engine, types.SideTypeSell, 30500)
		engine.processKLine(kline(30600, 30000))
		assert.Equal(t, []string{"SELL 30500"}, sides(*trades))
		assert.Len(t, engine.bidOrders, 1)
		assert.Equal(t, "30000", engine.lastPrice.String())
	})

	t.Run("the low is visited before the high", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		place(t, engine, types.SideTypeSell, 30500)
		engine.processKLine(kline(30600, 29400))
		assert.Equal(t, []string{"BUY 29500", "SELL 30500"}, sides(*trades))
		assert.Equal(t, "30000", engine.lastPrice.String())
	})

	t.Run("an order placed by the fill at the low can fill at the high", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		engine.OnOrderUpdate(func(o types.Order) {
			if o.Status == types.OrderStatusFilled && o.Side == types.SideTypeBuy {
				place(t, engine, types.SideTypeSell, 30500)
			}
		})
		engine.processKLine(kline(30600, 29400))
		assert.Equal(t, []string{"BUY 29500", "SELL 30500"}, sides(*trades))
	})

	t.Run("touching the price fills, one tick short does not", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		engine.processKLine(kline(30000, 29500.01))
		assert.Empty(t, *trades)
		engine.processKLine(kline(30000, 29500))
		assert.Equal(t, []string{"BUY 29500"}, sides(*trades))
	})

	t.Run("pessimistic maker fill needs one tick beyond the price", func(t *testing.T) {
		engine, trades := newEngine()
		engine.pessimisticMakerFill = true
		place(t, engine, types.SideTypeBuy, 29500)
		engine.processKLine(kline(30000, 29500))
		assert.Empty(t, *trades)
		engine.processKLine(kline(30000, 29499.99))
		assert.Equal(t, []string{"BUY 29500"}, sides(*trades))
	})

	t.Run("the low triggers a stop market sell", func(t *testing.T) {
		engine, trades := newEngine()
		_, _, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol: "BTCUSDT", Side: types.SideTypeSell, Type: types.OrderTypeStopMarket,
			Quantity: fixedpoint.NewFromFloat(0.001), Price: fixedpoint.NewFromFloat(29000.0),
			StopPrice: fixedpoint.NewFromFloat(29500.0), TimeInForce: types.TimeInForceGTC,
		})
		assert.NoError(t, err)
		engine.processKLine(kline(30000, 29400))
		assert.Equal(t, []string{"SELL 29400"}, sides(*trades))
	})

	t.Run("an order placed by the fill at the low fills on the way back to the close", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		engine.OnOrderUpdate(func(o types.Order) {
			if o.Status == types.OrderStatusFilled && o.Side == types.SideTypeBuy {
				place(t, engine, types.SideTypeSell, 29900)
			}
		})
		engine.processKLine(kline(30000, 29400))
		assert.Equal(t, []string{"BUY 29500", "SELL 29900"}, sides(*trades))
		assert.Equal(t, "30000", engine.lastPrice.String())
	})

	t.Run("an order placed by the fill at the high fills on the way back to the close", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeSell, 30500)
		engine.OnOrderUpdate(func(o types.Order) {
			if o.Status == types.OrderStatusFilled && o.Side == types.SideTypeSell {
				place(t, engine, types.SideTypeBuy, 30100)
			}
		})
		engine.processKLine(kline(30600, 30000))
		assert.Equal(t, []string{"SELL 30500", "BUY 30100"}, sides(*trades))
		assert.Equal(t, "30000", engine.lastPrice.String())
	})

	t.Run("the high triggers a stop market buy", func(t *testing.T) {
		engine, trades := newEngine()
		_, _, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol: "BTCUSDT", Side: types.SideTypeBuy, Type: types.OrderTypeStopMarket,
			Quantity: fixedpoint.NewFromFloat(0.001), Price: fixedpoint.NewFromFloat(31000.0),
			StopPrice: fixedpoint.NewFromFloat(30500.0), TimeInForce: types.TimeInForceGTC,
		})
		assert.NoError(t, err)
		engine.processKLine(kline(30600, 30000))
		assert.Equal(t, []string{"BUY 30600"}, sides(*trades))
		assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
	})

	t.Run("pessimistic maker fill sell needs one tick above the price", func(t *testing.T) {
		engine, trades := newEngine()
		engine.pessimisticMakerFill = true
		place(t, engine, types.SideTypeSell, 30500)
		engine.processKLine(kline(30500, 30000))
		assert.Empty(t, *trades)
		engine.processKLine(kline(30500.01, 30000))
		assert.Equal(t, []string{"SELL 30500"}, sides(*trades))
	})

	t.Run("the first kline with wicks fills at the low and the high", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeBuy, 29500)
		place(t, engine, types.SideTypeSell, 30500)
		engine.lastPrice = fixedpoint.Zero // the very first kline seeds the last price
		engine.processKLine(kline(30600, 29400))
		assert.Equal(t, []string{"BUY 29500", "SELL 30500"}, sides(*trades))
		assert.Equal(t, "30000", engine.lastPrice.String())
	})

	t.Run("a gapped kline fills on the gap and then on its wicks", func(t *testing.T) {
		engine, trades := newEngine()
		place(t, engine, types.SideTypeSell, 30500)
		place(t, engine, types.SideTypeSell, 31500)
		engine.processKLine(newKLine("BTCUSDT", types.Interval1m, t1.Add(time.Minute), 31000, 31600, 30800, 31000))
		assert.Equal(t, []string{"SELL 30500", "SELL 31500"}, sides(*trades))
		assert.Equal(t, "31000", engine.lastPrice.String())
	})

	t.Run("a flat kline fills nothing and leaves the books alone", func(t *testing.T) {
		for _, lastPrice := range []float64{30000.0, 0} { // 0: the very first kline seeds the last price
			engine, trades := newEngine()
			engine.lastPrice = fixedpoint.NewFromFloat(30000.0)
			place(t, engine, types.SideTypeBuy, 29500)
			place(t, engine, types.SideTypeSell, 30500)
			engine.lastPrice = fixedpoint.NewFromFloat(lastPrice)
			engine.processKLine(kline(30000, 30000))
			assert.Empty(t, *trades)
			assert.Len(t, engine.bidOrders, 1)
			assert.Len(t, engine.askOrders, 1)
			assert.Equal(t, "30000", engine.lastPrice.String())
		}
	})
}
