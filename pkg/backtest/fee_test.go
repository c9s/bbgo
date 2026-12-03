package backtest

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func Test_feeModeFunctionToken(t *testing.T) {
	market := getTestMarket()
	t.Run("sellOrder", func(t *testing.T) {
		order := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol:      market.Symbol,
				Side:        types.SideTypeSell,
				Type:        types.OrderTypeLimit,
				Quantity:    fixedpoint.NewFromFloat(0.1),
				Price:       fixedpoint.NewFromFloat(20000.0),
				TimeInForce: types.TimeInForceGTC,
			},
		}
		feeRate := fixedpoint.MustNewFromString("0.075%")
		fee, feeCurrency := feeModeFunctionToken(&order, &market, feeRate)
		assert.Equal(t, "1.5", fee.String())
		assert.Equal(t, "FEE", feeCurrency)
	})

	t.Run("buyOrder", func(t *testing.T) {
		order := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol:      market.Symbol,
				Side:        types.SideTypeBuy,
				Type:        types.OrderTypeLimit,
				Quantity:    fixedpoint.NewFromFloat(0.1),
				Price:       fixedpoint.NewFromFloat(20000.0),
				TimeInForce: types.TimeInForceGTC,
			},
		}

		feeRate := fixedpoint.MustNewFromString("0.075%")
		fee, feeCurrency := feeModeFunctionToken(&order, &market, feeRate)
		assert.Equal(t, "1.5", fee.String())
		assert.Equal(t, "FEE", feeCurrency)
	})
}

func Test_feeModeFunctionQuote(t *testing.T) {
	market := getTestMarket()
	t.Run("sellOrder", func(t *testing.T) {
		order := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol:      market.Symbol,
				Side:        types.SideTypeSell,
				Type:        types.OrderTypeLimit,
				Quantity:    fixedpoint.NewFromFloat(0.1),
				Price:       fixedpoint.NewFromFloat(20000.0),
				TimeInForce: types.TimeInForceGTC,
			},
		}
		feeRate := fixedpoint.MustNewFromString("0.075%")
		fee, feeCurrency := feeModeFunctionQuote(&order, &market, feeRate)
		assert.Equal(t, "1.5", fee.String())
		assert.Equal(t, "USDT", feeCurrency)
	})

	t.Run("buyOrder", func(t *testing.T) {
		order := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol:      market.Symbol,
				Side:        types.SideTypeBuy,
				Type:        types.OrderTypeLimit,
				Quantity:    fixedpoint.NewFromFloat(0.1),
				Price:       fixedpoint.NewFromFloat(20000.0),
				TimeInForce: types.TimeInForceGTC,
			},
		}

		feeRate := fixedpoint.MustNewFromString("0.075%")
		fee, feeCurrency := feeModeFunctionQuote(&order, &market, feeRate)
		assert.Equal(t, "1.5", fee.String())
		assert.Equal(t, "USDT", feeCurrency)
	})
}

func Test_feeModeFunctionNative(t *testing.T) {
	market := getTestMarket()
	t.Run("sellOrder", func(t *testing.T) {
		order := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol:      market.Symbol,
				Side:        types.SideTypeSell,
				Type:        types.OrderTypeLimit,
				Quantity:    fixedpoint.NewFromFloat(0.1),
				Price:       fixedpoint.NewFromFloat(20000.0),
				TimeInForce: types.TimeInForceGTC,
			},
		}
		feeRate := fixedpoint.MustNewFromString("0.075%")
		fee, feeCurrency := feeModeFunctionNative(&order, &market, feeRate)
		assert.Equal(t, "1.5", fee.String())
		assert.Equal(t, "USDT", feeCurrency)
	})

	t.Run("buyOrder", func(t *testing.T) {
		order := types.Order{
			SubmitOrder: types.SubmitOrder{
				Symbol:      market.Symbol,
				Side:        types.SideTypeBuy,
				Type:        types.OrderTypeLimit,
				Quantity:    fixedpoint.NewFromFloat(0.1),
				Price:       fixedpoint.NewFromFloat(20000.0),
				TimeInForce: types.TimeInForceGTC,
			},
		}

		feeRate := fixedpoint.MustNewFromString("0.075%")
		fee, feeCurrency := feeModeFunctionNative(&order, &market, feeRate)
		assert.Equal(t, "0.000075", fee.String())
		assert.Equal(t, "BTC", feeCurrency)
	})
}

func TestSimplePriceMatching_feePerUnit(t *testing.T) {
	market := getTestMarket()
	newEngine := func() *SimplePriceMatching {
		account := &types.Account{
			MakerFeeRate: fixedpoint.MustNewFromString("0.1%"),
			TakerFeeRate: fixedpoint.MustNewFromString("0.1%"),
		}
		account.UpdateBalances(types.BalanceMap{
			"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(100000.0)},
			"BTC":  {Currency: "BTC", Available: fixedpoint.NewFromFloat(10.0)},
		})
		return &SimplePriceMatching{
			account:         account,
			Market:          market,
			closedOrders:    make(map[uint64]types.Order),
			lastPrice:       fixedpoint.NewFromFloat(20000.0),
			feeModeFunction: feeModeFunctionQuote,
			makerFeePerUnit: fixedpoint.NewFromFloat(2.0),
			takerFeePerUnit: fixedpoint.NewFromFloat(5.0),
		}
	}

	t.Run("taker pays rate fee plus taker fee per unit", func(t *testing.T) {
		engine := newEngine()
		_, trade, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol:   market.Symbol,
			Side:     types.SideTypeBuy,
			Type:     types.OrderTypeMarket,
			Quantity: fixedpoint.NewFromFloat(2.0),
		})
		assert.NoError(t, err)
		if assert.NotNil(t, trade) {
			// 2 * 20000 * 0.1% + 2 * 5
			assert.Equal(t, "50", trade.Fee.String())
			assert.Equal(t, "USDT", trade.FeeCurrency)
		}
		// 100000 - 40000 - 50
		assert.Equal(t, "59950", engine.account.Balances()["USDT"].Available.String())
	})

	t.Run("maker pays rate fee plus maker fee per unit", func(t *testing.T) {
		engine := newEngine()
		_, trade, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeSell, 21000.0, 2.0))
		assert.NoError(t, err)
		assert.Nil(t, trade)

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(21500.0))
		if assert.Len(t, trades, 1) {
			// 2 * 21000 * 0.1% + 2 * 2
			assert.Equal(t, "46", trades[0].Fee.String())
			assert.Equal(t, "USDT", trades[0].FeeCurrency)
		}

		// 100000 + 2 * 21000 - 46
		balances := engine.account.Balances()
		assert.Equal(t, "141954", balances["USDT"].Available.String())
		assert.Equal(t, "0", balances["BTC"].Locked.String())
	})

	t.Run("fee per unit is not applied to a non-quote fee currency", func(t *testing.T) {
		engine := newEngine()
		engine.feeModeFunction = feeModeFunctionToken
		_, trade, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol:   market.Symbol,
			Side:     types.SideTypeBuy,
			Type:     types.OrderTypeMarket,
			Quantity: fixedpoint.NewFromFloat(2.0),
		})
		assert.NoError(t, err)
		if assert.NotNil(t, trade) {
			assert.Equal(t, "40", trade.Fee.String())
			assert.Equal(t, FeeToken, trade.FeeCurrency)
		}
	})
}

func Test_validateFeePerUnit(t *testing.T) {
	withFee := bbgo.BacktestAccount{TakerFeePerUnit: fixedpoint.NewFromFloat(5.0)}

	// the zero value of the fee mode (feeMode omitted) is quote
	var defaultFeeMode bbgo.BacktestFeeMode
	assert.NoError(t, validateFeePerUnit(defaultFeeMode, withFee))
	assert.NoError(t, validateFeePerUnit(bbgo.BacktestFeeModeQuote, withFee))
	assert.Error(t, validateFeePerUnit(bbgo.BacktestFeeModeNative, withFee))
	assert.Error(t, validateFeePerUnit(bbgo.BacktestFeeModeToken, withFee))

	// a maker-only fee per unit is validated the same way
	makerOnly := bbgo.BacktestAccount{MakerFeePerUnit: fixedpoint.NewFromFloat(2.0)}
	assert.NoError(t, validateFeePerUnit(bbgo.BacktestFeeModeQuote, makerOnly))
	assert.Error(t, validateFeePerUnit(bbgo.BacktestFeeModeNative, makerOnly))

	// a negative fee per unit would be a rebate on every fill
	assert.Error(t, validateFeePerUnit(bbgo.BacktestFeeModeQuote, bbgo.BacktestAccount{MakerFeePerUnit: fixedpoint.NewFromFloat(-1.0)}))
	assert.Error(t, validateFeePerUnit(bbgo.BacktestFeeModeQuote, bbgo.BacktestAccount{TakerFeePerUnit: fixedpoint.NewFromFloat(-1.0)}))

	// without a fee per unit, every fee mode stays valid
	assert.NoError(t, validateFeePerUnit(bbgo.BacktestFeeModeNative, bbgo.BacktestAccount{}))
	assert.NoError(t, validateFeePerUnit(bbgo.BacktestFeeModeToken, bbgo.BacktestAccount{}))
}

func TestSimplePriceMatching_feePerUnitBuyReserve(t *testing.T) {
	market := getTestMarket()
	newEngine := func(usdt float64) *SimplePriceMatching {
		account := &types.Account{}
		account.UpdateBalances(types.BalanceMap{
			"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(usdt)},
		})
		return &SimplePriceMatching{
			account:         account,
			Market:          market,
			closedOrders:    make(map[uint64]types.Order),
			lastPrice:       fixedpoint.NewFromFloat(20000.0),
			feeModeFunction: feeModeFunctionQuote,
			makerFeePerUnit: fixedpoint.NewFromFloat(2.0),
			takerFeePerUnit: fixedpoint.NewFromFloat(5.0),
		}
	}
	marketBuy := types.SubmitOrder{
		Symbol:   market.Symbol,
		Side:     types.SideTypeBuy,
		Type:     types.OrderTypeMarket,
		Quantity: fixedpoint.NewFromFloat(1.0),
	}

	t.Run("a buy order that can not pay its fee per unit is rejected", func(t *testing.T) {
		engine := newEngine(20000.0)
		_, trade, err := engine.PlaceOrder(marketBuy)
		assert.Error(t, err)
		assert.Nil(t, trade)
		assert.Equal(t, "20000", engine.account.Balances()["USDT"].Available.String())
	})

	t.Run("a buy order with the exact balance for the fee leaves a zero balance", func(t *testing.T) {
		engine := newEngine(20005.0)
		_, trade, err := engine.PlaceOrder(marketBuy)
		assert.NoError(t, err)
		assert.NotNil(t, trade)
		balances := engine.account.Balances()
		assert.Equal(t, "0", balances["USDT"].Available.String())
		assert.Equal(t, "0", balances["USDT"].Locked.String())
	})

	t.Run("a resting buy order reserves the higher fee and releases it on cancel and on fill", func(t *testing.T) {
		engine := newEngine(100000.0)
		order, _, err := engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 19000.0, 2.0))
		assert.NoError(t, err)
		// 2 * 19000 + 2 * 5
		assert.Equal(t, "38010", engine.account.Balances()["USDT"].Locked.String())

		_, err = engine.CancelOrder(*order)
		assert.NoError(t, err)
		assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
		assert.Equal(t, "100000", engine.account.Balances()["USDT"].Available.String())

		_, _, err = engine.PlaceOrder(newLimitOrder(market.Symbol, types.SideTypeBuy, 19000.0, 2.0))
		assert.NoError(t, err)
		_, trades := engine.sellToPrice(fixedpoint.NewFromFloat(18500.0))
		if assert.Len(t, trades, 1) {
			// maker: 2 * 2
			assert.Equal(t, "4", trades[0].Fee.String())
		}
		// 100000 - 38000 - 4
		assert.Equal(t, "61996", engine.account.Balances()["USDT"].Available.String())
		assert.Equal(t, "0", engine.account.Balances()["USDT"].Locked.String())
	})
}

func TestNewExchange_rejectsInvalidFeePerUnit(t *testing.T) {
	newConfig := func(feeMode bbgo.BacktestFeeMode, account bbgo.BacktestAccount) *bbgo.Backtest {
		return &bbgo.Backtest{
			FeeMode:  feeMode,
			Accounts: map[string]bbgo.BacktestAccount{"binance": account},
		}
	}

	// the validation runs before the markets are loaded, so no exchange is needed
	ex, err := NewExchange(types.ExchangeBinance, nil, nil, newConfig(bbgo.BacktestFeeModeToken, bbgo.BacktestAccount{
		TakerFeePerUnit: fixedpoint.NewFromFloat(5.0),
	}))
	assert.Error(t, err)
	assert.Nil(t, ex)

	ex, err = NewExchange(types.ExchangeBinance, nil, nil, newConfig(bbgo.BacktestFeeModeQuote, bbgo.BacktestAccount{
		MakerFeePerUnit: fixedpoint.NewFromFloat(-1.0),
	}))
	assert.Error(t, err)
	assert.Nil(t, ex)
}

func TestExchange_addMatchingBookFeePerUnit(t *testing.T) {
	market := getTestMarket()
	e := &Exchange{
		sourceName: types.ExchangeBinance,
		account:    getTestAccount(),
		config: &bbgo.Backtest{
			Accounts: map[string]bbgo.BacktestAccount{
				"binance": {
					MakerFeePerUnit: fixedpoint.NewFromFloat(2.0),
					TakerFeePerUnit: fixedpoint.NewFromFloat(5.0),
				},
			},
		},
		matchingBooks: make(map[string]*SimplePriceMatching),
	}
	e._addMatchingBook(market.Symbol, market)

	book := e.matchingBooks[market.Symbol]
	assert.Equal(t, "2", book.makerFeePerUnit.String())
	assert.Equal(t, "5", book.takerFeePerUnit.String())
}

func TestSimplePriceMatching_triggeredStopMarketOrderIsTaker(t *testing.T) {
	market := getTestMarket()
	account := &types.Account{
		MakerFeeRate: fixedpoint.MustNewFromString("0.1%"),
		TakerFeeRate: fixedpoint.MustNewFromString("0.2%"),
	}
	account.UpdateBalances(types.BalanceMap{
		"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(100000.0)},
		"BTC":  {Currency: "BTC", Available: fixedpoint.NewFromFloat(10.0)},
	})
	engine := &SimplePriceMatching{
		account:         account,
		Market:          market,
		closedOrders:    make(map[uint64]types.Order),
		lastPrice:       fixedpoint.NewFromFloat(20000.0),
		feeModeFunction: feeModeFunctionQuote,
		makerFeePerUnit: fixedpoint.NewFromFloat(2.0),
		takerFeePerUnit: fixedpoint.NewFromFloat(5.0),
	}

	_, trade, err := engine.PlaceOrder(types.SubmitOrder{
		Symbol:    market.Symbol,
		Side:      types.SideTypeSell,
		Type:      types.OrderTypeStopMarket,
		Quantity:  fixedpoint.NewFromFloat(1.0),
		StopPrice: fixedpoint.NewFromFloat(19000.0),
	})
	assert.NoError(t, err)
	assert.Nil(t, trade)

	_, trades := engine.sellToPrice(fixedpoint.NewFromFloat(18000.0))
	if assert.Len(t, trades, 1) {
		assert.False(t, trades[0].IsMaker)
		// 1 * 18000 * 0.2% + 1 * 5
		assert.Equal(t, "41", trades[0].Fee.String())
	}
}

func TestSimplePriceMatching_feePerUnitBuyPaths(t *testing.T) {
	market := getTestMarket()
	newEngine := func(maker, taker float64) *SimplePriceMatching {
		account := &types.Account{}
		account.UpdateBalances(types.BalanceMap{
			"USDT": {Currency: "USDT", Available: fixedpoint.NewFromFloat(100000.0)},
		})
		return &SimplePriceMatching{
			account:         account,
			Market:          market,
			closedOrders:    make(map[uint64]types.Order),
			lastPrice:       fixedpoint.NewFromFloat(20000.0),
			feeModeFunction: feeModeFunctionQuote,
			makerFeePerUnit: fixedpoint.NewFromFloat(maker),
			takerFeePerUnit: fixedpoint.NewFromFloat(taker),
		}
	}
	usdt := func(engine *SimplePriceMatching) types.Balance { return engine.account.Balances()["USDT"] }

	t.Run("a triggered stop market buy pays the taker fee and releases its reserve", func(t *testing.T) {
		engine := newEngine(2.0, 5.0)
		_, trade, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeStopMarket,
			Quantity: fixedpoint.NewFromFloat(1.0), StopPrice: fixedpoint.NewFromFloat(21000.0),
		})
		assert.NoError(t, err)
		assert.Nil(t, trade)
		assert.Equal(t, "21005", usdt(engine).Locked.String())

		_, trades := engine.buyToPrice(fixedpoint.NewFromFloat(21000.0))
		if assert.Len(t, trades, 1) {
			assert.False(t, trades[0].IsMaker)
			assert.Equal(t, "5", trades[0].Fee.String())
		}
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "78995", usdt(engine).Available.String())
	})

	t.Run("an immediately filled limit buy releases the price improvement and its reserve", func(t *testing.T) {
		engine := newEngine(2.0, 5.0)
		_, trade, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeLimit,
			Quantity: fixedpoint.NewFromFloat(1.0), Price: fixedpoint.NewFromFloat(21000.0),
			TimeInForce: types.TimeInForceGTC,
		})
		assert.NoError(t, err)
		if assert.NotNil(t, trade) {
			assert.False(t, trade.IsMaker)
			assert.Equal(t, "5", trade.Fee.String())
		}
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "79995", usdt(engine).Available.String())
	})

	t.Run("the higher maker fee per unit is reserved", func(t *testing.T) {
		engine := newEngine(5.0, 2.0)
		_, trade, err := engine.PlaceOrder(types.SubmitOrder{
			Symbol: market.Symbol, Side: types.SideTypeBuy, Type: types.OrderTypeLimit,
			Quantity: fixedpoint.NewFromFloat(1.0), Price: fixedpoint.NewFromFloat(19000.0),
			TimeInForce: types.TimeInForceGTC,
		})
		assert.NoError(t, err)
		assert.Nil(t, trade)
		assert.Equal(t, "19005", usdt(engine).Locked.String())

		_, trades := engine.sellToPrice(fixedpoint.NewFromFloat(18000.0))
		if assert.Len(t, trades, 1) {
			assert.True(t, trades[0].IsMaker)
			assert.Equal(t, "5", trades[0].Fee.String())
		}
		assert.Equal(t, "0", usdt(engine).Locked.String())
		assert.Equal(t, "80995", usdt(engine).Available.String())
	})
}
