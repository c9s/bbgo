package backtest

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/envvar"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
)

var orderID uint64 = 1
var tradeID uint64 = 1

func incOrderID() uint64 {
	return atomic.AddUint64(&orderID, 1)
}

func incTradeID() uint64 {
	return atomic.AddUint64(&tradeID, 1)
}

var klineMatchingLogger *logrus.Entry = nil

// FeeToken is used to simulate the exchange platform fee token
// This is to ease the back-testing environment for closing positions.
const FeeToken = "FEE"

var useFeeToken = true

func init() {
	logger := logrus.New()
	if v, ok := envvar.Bool("DEBUG_MATCHING"); ok && v {
		logger.SetLevel(logrus.DebugLevel)
	} else {
		logger.SetLevel(logrus.ErrorLevel)
	}
	klineMatchingLogger = logger.WithField("backtest", "klineEngine")

	if v, ok := envvar.Bool("BACKTEST_USE_FEE_TOKEN"); ok {
		useFeeToken = v
	}
}

// SimplePriceMatching implements a simple kline data driven matching engine for backtest
//
//go:generate callbackgen -type SimplePriceMatching
type SimplePriceMatching struct {
	Symbol string
	Market types.Market

	mu           sync.Mutex
	bidOrders    []types.Order
	askOrders    []types.Order
	closedOrders map[uint64]types.Order

	klineCache  map[types.Interval]types.KLine
	lastPrice   fixedpoint.Value
	lastKLine   types.KLine
	nextKLine   *types.KLine
	currentTime time.Time

	feeModeFunction FeeModeFunction

	// makerFeePerUnit and takerFeePerUnit are fixed quote-currency fees per unit of base quantity
	makerFeePerUnit fixedpoint.Value
	takerFeePerUnit fixedpoint.Value

	pessimisticMakerFill bool

	// expireOrdersOnGap cancels the resting orders when the gap between two klines exceeds it,
	// zero means disabled
	expireOrdersOnGap time.Duration

	account *types.Account

	tradeUpdateCallbacks   []func(trade types.Trade)
	orderUpdateCallbacks   []func(order types.Order)
	balanceUpdateCallbacks []func(balances types.BalanceMap)
}

func (m *SimplePriceMatching) Prepare(srv service.BackTestable, exchange *Exchange, startTime time.Time) error {
	if !m.lastPrice.IsZero() {
		// no prepare work needed
		return nil
	}
	// set the last price
	lastMinute := startTime.Add(-time.Minute).Truncate(time.Minute)
	klines, err := srv.QueryKLinesBackward(exchange, m.Symbol, types.Interval1m, lastMinute, 1)
	if err != nil {
		return fmt.Errorf("failed to query last minute kline for symbol %s: %w", m.Symbol, err)
	}
	if len(klines) == 0 {
		return fmt.Errorf("no kline data found for symbol %s 1m before start time: %s", m.Symbol, lastMinute)
	}
	m.lastPrice = klines[0].Close
	m.currentTime = klines[0].EndTime.Time()
	return nil
}

func (m *SimplePriceMatching) CancelOrder(o types.Order) (types.Order, error) {
	found := false

	switch o.Side {

	case types.SideTypeBuy:
		m.mu.Lock()
		var orders []types.Order
		for _, order := range m.bidOrders {
			if o.OrderID == order.OrderID {
				found = true
				continue
			}
			orders = append(orders, order)
		}
		m.bidOrders = orders
		m.mu.Unlock()

	case types.SideTypeSell:
		m.mu.Lock()
		var orders []types.Order
		for _, order := range m.askOrders {
			if o.OrderID == order.OrderID {
				found = true
				continue
			}
			orders = append(orders, order)
		}
		m.askOrders = orders
		m.mu.Unlock()
	}

	if !found {
		return o, fmt.Errorf("cancel order failed, order %d not found: %+v", o.OrderID, o)
	}

	switch o.Side {
	case types.SideTypeBuy:
		// a stop market order has no limit price, PlaceOrder locked the quote balance by its stop price
		price := o.Price
		if o.Type == types.OrderTypeStopMarket {
			price = o.StopPrice
		}

		if err := m.account.UnlockBalance(m.Market.QuoteCurrency, price.Mul(o.Quantity).Add(m.buyFeeReserve(o.Quantity))); err != nil {
			return o, err
		}

	case types.SideTypeSell:
		if err := m.account.UnlockBalance(m.Market.BaseCurrency, o.Quantity); err != nil {
			return o, err
		}
	}

	o.Status = types.OrderStatusCanceled
	m.EmitOrderUpdate(o)
	m.EmitBalanceUpdate(m.account.Balances())
	return o, nil
}

// PlaceOrder returns the created order object, executed trade (if any) and error
func (m *SimplePriceMatching) PlaceOrder(o types.SubmitOrder) (*types.Order, *types.Trade, error) {
	if o.Type == types.OrderTypeMarket {
		if m.lastPrice.IsZero() {
			panic("unexpected error: for market order, the last price can not be zero")
		}
	}

	isTaker := o.Type == types.OrderTypeMarket || isLimitTakerOrder(o, m.lastPrice)

	// price for checking account balance, default price
	price := o.Price

	switch o.Type {
	case types.OrderTypeMarket:
		price = m.Market.TruncatePrice(m.lastPrice)

	case types.OrderTypeStopMarket:
		// the actual price might be different.
		o.StopPrice = m.Market.TruncatePrice(o.StopPrice)
		price = o.StopPrice

	case types.OrderTypeLimit, types.OrderTypeStopLimit, types.OrderTypeLimitMaker:
		o.Price = m.Market.TruncatePrice(o.Price)
		price = o.Price
	}

	o.Quantity = m.Market.TruncateQuantity(o.Quantity)

	if o.Quantity.Compare(m.Market.MinQuantity) < 0 {
		return nil, nil, fmt.Errorf("order quantity %s is less than minQuantity %s, order: %+v", o.Quantity.String(), m.Market.MinQuantity.String(), o)
	}

	quoteQuantity := o.Quantity.Mul(price)
	if quoteQuantity.Compare(m.Market.MinNotional) < 0 {
		return nil, nil, fmt.Errorf("order amount %s is less than minNotional %s, order: %+v", quoteQuantity.String(), m.Market.MinNotional.String(), o)
	}

	switch o.Side {
	case types.SideTypeBuy:
		// the fee per unit is paid in the quote currency, reserve it so that the fill can not overdraw the balance
		if err := m.account.LockBalance(m.Market.QuoteCurrency, quoteQuantity.Add(m.buyFeeReserve(o.Quantity))); err != nil {
			return nil, nil, err
		}

	case types.SideTypeSell:
		if err := m.account.LockBalance(m.Market.BaseCurrency, o.Quantity); err != nil {
			return nil, nil, err
		}
	}

	m.EmitBalanceUpdate(m.account.Balances())

	// start from one
	orderID := incOrderID()
	order := m.newOrder(o, orderID)

	if isTaker {
		var price fixedpoint.Value
		if order.Type == types.OrderTypeMarket {
			order.Price = m.Market.TruncatePrice(m.lastPrice)
			price = order.Price
		} else if order.Type == types.OrderTypeLimit {
			// if limit order's price is with the range of next kline
			// we assume it will be traded as a maker trade, and is traded at its original price
			// TODO: if it is treated as a maker trade, fee should be specially handled
			// otherwise, set NextKLine.Close(i.e., m.LastPrice) to be the taker traded price
			if !m.pessimisticMakerFill && m.nextKLine != nil && m.nextKLine.High.Compare(order.Price) > 0 && order.Side == types.SideTypeBuy {
				order.AveragePrice = order.Price
			} else if !m.pessimisticMakerFill && m.nextKLine != nil && m.nextKLine.Low.Compare(order.Price) < 0 && order.Side == types.SideTypeSell {
				order.AveragePrice = order.Price
			} else {
				order.AveragePrice = m.Market.TruncatePrice(m.lastPrice)
			}
			price = order.AveragePrice
		}

		// emit the order update for Status:New
		m.EmitOrderUpdate(order)

		// copy the order object to avoid side effect (for different callbacks)
		var order2 = order

		// emit trade before we publish order
		trade := m.newTradeFromOrder(&order2, false, price)
		m.executeTrade(trade)

		// unlock the rest balances for limit taker
		if order.Type == types.OrderTypeLimit {
			if order.AveragePrice.IsZero() {
				return nil, nil, fmt.Errorf("the average price of the given limit taker order can not be zero")
			}

			switch o.Side {
			case types.SideTypeBuy:
				// limit buy taker, the order price is higher than the current best ask price
				// the executed price is lower than the given price, so we will use less quote currency to buy the base asset.
				amount := order.Price.Sub(order.AveragePrice).Mul(order.Quantity)
				if amount.Sign() > 0 {
					if err := m.account.UnlockBalance(m.Market.QuoteCurrency, amount); err != nil {
						return nil, nil, err
					}
					m.EmitBalanceUpdate(m.account.Balances())
				}

			case types.SideTypeSell:
				// limit sell taker, the order price is lower than the current best bid price
				// the executed price is higher than the given price, so we will get more quote currency back
				amount := order.AveragePrice.Sub(order.Price).Mul(order.Quantity)
				if amount.Sign() > 0 {
					m.account.AddBalance(m.Market.QuoteCurrency, amount)
					m.EmitBalanceUpdate(m.account.Balances())
				}
			}
		}

		// update the order status
		order2.Status = types.OrderStatusFilled
		order2.ExecutedQuantity = order2.Quantity
		order2.IsWorking = false
		m.EmitOrderUpdate(order2)

		// let the exchange emit the "FILLED" order update (we need the closed order)
		// m.EmitOrderUpdate(order2)
		return &order2, &trade, nil
	}

	// For limit maker orders (open status)
	switch o.Side {

	case types.SideTypeBuy:
		m.mu.Lock()
		m.bidOrders = append(m.bidOrders, order)
		m.mu.Unlock()

	case types.SideTypeSell:
		m.mu.Lock()
		m.askOrders = append(m.askOrders, order)
		m.mu.Unlock()
	}

	m.EmitOrderUpdate(order) // emit order New status
	return &order, nil, nil
}

func (m *SimplePriceMatching) executeTrade(trade types.Trade) {
	var err error
	// execute trade, update account balances
	if trade.IsBuyer {
		err = m.account.UseLockedBalance(m.Market.QuoteCurrency, trade.QuoteQuantity)

		// release the fee reserve of the buy order, the fee itself is deducted below
		if reserve := m.buyFeeReserve(trade.Quantity); err == nil && reserve.Sign() > 0 {
			err = m.account.UnlockBalance(m.Market.QuoteCurrency, reserve)
		}

		// all-in buy trade, we can only deduct the fee from the quote quantity and re-calculate the base quantity
		switch trade.FeeCurrency {
		case m.Market.QuoteCurrency:
			m.account.AddBalance(m.Market.QuoteCurrency, trade.Fee.Neg())
			m.account.AddBalance(m.Market.BaseCurrency, trade.Quantity)
		case m.Market.BaseCurrency:
			m.account.AddBalance(m.Market.BaseCurrency, trade.Quantity.Sub(trade.Fee))
		default:
			m.account.AddBalance(m.Market.BaseCurrency, trade.Quantity)
		}

	} else { // sell trade
		err = m.account.UseLockedBalance(m.Market.BaseCurrency, trade.Quantity)

		switch trade.FeeCurrency {
		case m.Market.QuoteCurrency:
			m.account.AddBalance(m.Market.QuoteCurrency, trade.QuoteQuantity.Sub(trade.Fee))
		case m.Market.BaseCurrency:
			m.account.AddBalance(m.Market.BaseCurrency, trade.Fee.Neg())
			m.account.AddBalance(m.Market.QuoteCurrency, trade.QuoteQuantity)
		default:
			m.account.AddBalance(m.Market.QuoteCurrency, trade.QuoteQuantity)
		}
	}

	if err != nil {
		panic(errors.Wrapf(err, "executeTrade exception, wanted to use more than the locked balance"))
	}

	m.EmitTradeUpdate(trade)
	m.EmitBalanceUpdate(m.account.Balances())
}

// settleStopMarketBuyLock replaces the locked quote balance of a triggered stop market buy order, which PlaceOrder
// locked by its stop price, with the balance for the price it fills at. It returns false if the balance can not
// cover the fill price; the balance of the order is released in that case, a later triggered order may need it.
func (m *SimplePriceMatching) settleStopMarketBuyLock(o types.Order, price fixedpoint.Value) bool {
	if price.Compare(o.StopPrice) == 0 {
		return true
	}

	// unlock and lock the whole amounts instead of moving the difference: the fill uses exactly
	// price * quantity, and a difference of two products does not add up to it in every fixedpoint implementation
	m.unlockStopMarketBuy(o)
	if err := m.account.LockBalance(m.Market.QuoteCurrency, price.Mul(o.Quantity).Add(m.buyFeeReserve(o.Quantity))); err != nil {
		klineMatchingLogger.WithError(err).Warnf("stop market buy order %d is rejected at the triggered price %s", o.OrderID, price.String())
		return false
	}

	return true
}

// unlockStopMarketBuy releases the quote balance PlaceOrder locked for a stop market buy order
func (m *SimplePriceMatching) unlockStopMarketBuy(o types.Order) {
	if err := m.account.UnlockBalance(m.Market.QuoteCurrency, o.StopPrice.Mul(o.Quantity).Add(m.buyFeeReserve(o.Quantity))); err != nil {
		panic(errors.Wrapf(err, "unable to unlock the balance of stop market order %d", o.OrderID))
	}
}

// storeRejectedStopMarketBuyOrders closes the triggered stop market buy orders that the balance can not pay for at
// the triggered price, like an exchange rejects a market order with insufficient balance. The orders are already
// removed from the order book and their balances unlocked. They are stored before any update of the price move is
// emitted, so that they are queryable from every update callback; emitRejectedStopMarketBuyOrders emits their updates.
func (m *SimplePriceMatching) storeRejectedStopMarketBuyOrders(orders []types.Order) {
	for i := range orders {
		orders[i].Status = types.OrderStatusRejected
		orders[i].IsWorking = false
		orders[i].UpdateTime = types.Time(m.currentTime)
		m.closedOrders[orders[i].OrderID] = orders[i]
	}
}

func (m *SimplePriceMatching) emitRejectedStopMarketBuyOrders(orders []types.Order) {
	for _, o := range orders {
		m.EmitOrderUpdate(o)
		m.EmitBalanceUpdate(m.account.Balances())
	}
}

// buyFeeReserve returns the quote balance a buy order reserves for its fee per unit.
// Whether the order fills as a maker or as a taker is not known when it is placed, so the higher fee is reserved.
func (m *SimplePriceMatching) buyFeeReserve(quantity fixedpoint.Value) fixedpoint.Value {
	return quantity.Mul(fixedpoint.Max(m.makerFeePerUnit, m.takerFeePerUnit))
}

func (m *SimplePriceMatching) getFeeRate(isMaker bool) (feeRate fixedpoint.Value) {
	// BINANCE uses 0.1% for both maker and taker
	// MAX uses 0.050% for maker and 0.15% for taker
	if isMaker {
		feeRate = m.account.MakerFeeRate
	} else {
		feeRate = m.account.TakerFeeRate
	}
	return feeRate
}

func (m *SimplePriceMatching) newTradeFromOrder(order *types.Order, isMaker bool, price fixedpoint.Value) types.Trade {
	// BINANCE uses 0.1% for both maker and taker
	// MAX uses 0.050% for maker and 0.15% for taker
	var feeRate = m.getFeeRate(isMaker)
	var quoteQuantity = order.Quantity.Mul(price)
	var fee fixedpoint.Value
	var feeCurrency string

	if m.feeModeFunction != nil {
		fee, feeCurrency = m.feeModeFunction(order, &m.Market, feeRate)
	} else {
		fee, feeCurrency = feeModeFunctionQuote(order, &m.Market, feeRate)
	}

	// the fixed fee is denominated in the quote currency, NewExchange rejects the other fee modes
	if feeCurrency == m.Market.QuoteCurrency {
		fee = fee.Add(feePerUnit(order, isMaker, m.makerFeePerUnit, m.takerFeePerUnit))
	}

	// update order time
	order.UpdateTime = types.Time(m.currentTime)

	var id = incTradeID()
	return types.Trade{
		ID:            id,
		OrderID:       order.OrderID,
		Exchange:      types.ExchangeBacktest,
		Price:         price,
		Quantity:      order.Quantity,
		QuoteQuantity: quoteQuantity,
		Symbol:        order.Symbol,
		Side:          order.Side,
		IsBuyer:       order.Side == types.SideTypeBuy,
		IsMaker:       isMaker,
		Time:          types.Time(m.currentTime),
		Fee:           fee,
		FeeCurrency:   feeCurrency,
	}
}

// buyToPrice means price go up and the limit sell should be triggered
func (m *SimplePriceMatching) buyToPrice(price fixedpoint.Value) (closedOrders []types.Order, trades []types.Trade) {
	var rejectedOrders []types.Order
	klineMatchingLogger.Debugf("kline buy to price %s", price.String())

	var bidOrders []types.Order
	for _, o := range m.bidOrders {
		switch o.Type {

		case types.OrderTypeStopMarket:
			// if the stop price is higher than last price, and the current price is higher than stop price
			if o.StopPrice.Compare(m.lastPrice) > 0 && o.StopPrice.Compare(price) <= 0 {
				if !m.settleStopMarketBuyLock(o, price) {
					rejectedOrders = append(rejectedOrders, o)
					break
				}

				o.Type = types.OrderTypeMarket
				o.ExecutedQuantity = o.Quantity
				o.Price = price
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				// not triggering it, put it back
				bidOrders = append(bidOrders, o)
				break
			}

		case types.OrderTypeStopLimit:
			// the price is still lower than the stop price, we will put the order back to the list
			if price.Compare(o.StopPrice) < 0 {
				bidOrders = append(bidOrders, o)
				break
			}

			// convert this order to limit order
			// we use value object here, so it's a copy
			o.Type = types.OrderTypeLimit

			// is it a taker order?
			// higher than the current price, then it's a taker order
			if o.Price.Compare(price) >= 0 {
				// limit buy taker order, move it to the closed order
				// we assume that we have no price slippage here, so the latest price will be the executed price
				o.AveragePrice = price
				o.ExecutedQuantity = o.Quantity
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				// keep it as a maker order
				bidOrders = append(bidOrders, o)
			}
		default:
			bidOrders = append(bidOrders, o)
		}
	}
	m.bidOrders = bidOrders

	var askOrders []types.Order
	for _, o := range m.askOrders {
		switch o.Type {

		case types.OrderTypeStopMarket:
			// if the stop price is higher than last price, and the current price is higher than stop price
			if o.StopPrice.Compare(m.lastPrice) > 0 && o.StopPrice.Compare(price) <= 0 {
				o.Type = types.OrderTypeMarket
				o.ExecutedQuantity = o.Quantity
				o.Price = price
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				// not triggering it, put it back
				askOrders = append(askOrders, o)
				break
			}

		case types.OrderTypeStopLimit:
			// should we trigger the order?
			if o.StopPrice.Compare(m.lastPrice) > 0 && o.StopPrice.Compare(price) <= 0 {
				o.Type = types.OrderTypeLimit

				// is it a taker order?
				// higher than the current price, then it's a taker order
				if o.Price.Compare(price) <= 0 {
					// limit sell order as taker, move it to the closed order
					// we assume that we have no price slippage here, so the latest price will be the executed price
					// TODO: simulate slippage here
					o.AveragePrice = price
					o.ExecutedQuantity = o.Quantity
					o.Status = types.OrderStatusFilled
					closedOrders = append(closedOrders, o)
				} else {
					// maker order
					askOrders = append(askOrders, o)
				}
			} else {
				askOrders = append(askOrders, o)
				break
			}

		case types.OrderTypeLimit, types.OrderTypeLimitMaker:
			if m.shouldFillRestingSell(o, price) {
				o.ExecutedQuantity = o.Quantity
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				askOrders = append(askOrders, o)
			}

		default:
			askOrders = append(askOrders, o)
		}

	}

	m.askOrders = askOrders
	m.lastPrice = price

	m.storeRejectedStopMarketBuyOrders(rejectedOrders)

	for i := range closedOrders {
		o := closedOrders[i]
		executedPrice := o.Price
		if !o.AveragePrice.IsZero() {
			executedPrice = o.AveragePrice
		}

		trade := m.newTradeFromOrder(&o, !isTriggeredMarketOrder(o) && !isTakerOrder(o), executedPrice)
		m.executeTrade(trade)
		closedOrders[i] = o

		trades = append(trades, trade)

		m.EmitOrderUpdate(o)

		m.closedOrders[o.OrderID] = o
	}

	m.emitRejectedStopMarketBuyOrders(rejectedOrders)

	return closedOrders, trades
}

// sellToPrice simulates the price trend in down direction.
// When price goes down, buy orders should be executed, and the stop orders should be triggered.
func (m *SimplePriceMatching) sellToPrice(price fixedpoint.Value) (closedOrders []types.Order, trades []types.Trade) {
	var rejectedOrders []types.Order
	klineMatchingLogger.Debugf("kline sell to price %s", price.String())

	// in this section we handle --- the price goes lower, and we trigger the stop sell
	var askOrders []types.Order
	for _, o := range m.askOrders {
		switch o.Type {

		case types.OrderTypeStopMarket:
			if o.StopPrice.Compare(m.lastPrice) < 0 && o.StopPrice.Compare(price) >= 0 {
				o.Type = types.OrderTypeMarket
				o.ExecutedQuantity = o.Quantity
				o.Price = price
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				askOrders = append(askOrders, o)
				break
			}

		case types.OrderTypeStopLimit:
			// if the price is lower than the stop price
			// we should trigger the stop sell order
			if o.StopPrice.Compare(m.lastPrice) < 0 && o.StopPrice.Compare(price) >= 0 {
				o.Type = types.OrderTypeLimit

				// handle TAKER SELL
				// if the order price is lower than the current price
				// it's a taker order
				if o.Price.Compare(price) <= 0 {
					o.AveragePrice = price
					o.ExecutedQuantity = o.Quantity
					o.Status = types.OrderStatusFilled
					closedOrders = append(closedOrders, o)
				} else {
					askOrders = append(askOrders, o)
				}
			} else {
				askOrders = append(askOrders, o)
				break
			}

		default:
			askOrders = append(askOrders, o)
		}
	}
	m.askOrders = askOrders

	var bidOrders []types.Order
	for _, o := range m.bidOrders {
		switch o.Type {

		case types.OrderTypeStopMarket:
			// price goes down and if the stop price is still lower than the current price
			// or the stop price is not touched
			// then we should skip this order
			if o.StopPrice.Compare(m.lastPrice) < 0 && o.StopPrice.Compare(price) >= 0 {
				if !m.settleStopMarketBuyLock(o, price) {
					rejectedOrders = append(rejectedOrders, o)
					break
				}

				o.Type = types.OrderTypeMarket
				o.ExecutedQuantity = o.Quantity
				o.Price = price
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				bidOrders = append(bidOrders, o)
				break
			}

		case types.OrderTypeStopLimit:
			// price goes down and if the stop price is still lower than the current price
			// or the stop price is not touched
			// then we should skip this order
			if o.StopPrice.Compare(m.lastPrice) < 0 && o.StopPrice.Compare(price) >= 0 {
				o.Type = types.OrderTypeLimit

				// handle TAKER order
				if o.Price.Compare(price) >= 0 {
					o.AveragePrice = price
					o.ExecutedQuantity = o.Quantity
					o.Status = types.OrderStatusFilled
					closedOrders = append(closedOrders, o)
				} else {
					bidOrders = append(bidOrders, o)
				}
			} else {
				bidOrders = append(bidOrders, o)
				break
			}

		case types.OrderTypeLimit, types.OrderTypeLimitMaker:
			if m.shouldFillRestingBuy(o, price) {
				o.ExecutedQuantity = o.Quantity
				o.Status = types.OrderStatusFilled
				closedOrders = append(closedOrders, o)
			} else {
				bidOrders = append(bidOrders, o)
			}

		default:
			bidOrders = append(bidOrders, o)
		}
	}

	m.bidOrders = bidOrders
	m.lastPrice = price

	m.storeRejectedStopMarketBuyOrders(rejectedOrders)

	for i := range closedOrders {
		o := closedOrders[i]
		executedPrice := o.Price
		if !o.AveragePrice.IsZero() {
			executedPrice = o.AveragePrice
		}

		trade := m.newTradeFromOrder(&o, !isTriggeredMarketOrder(o) && !isTakerOrder(o), executedPrice)
		m.executeTrade(trade)
		closedOrders[i] = o

		trades = append(trades, trade)

		m.EmitOrderUpdate(o)

		m.closedOrders[o.OrderID] = o
	}

	m.emitRejectedStopMarketBuyOrders(rejectedOrders)

	return closedOrders, trades
}

func (m *SimplePriceMatching) getOrder(orderID uint64) (types.Order, bool) {
	if o, ok := m.closedOrders[orderID]; ok {
		return o, true
	}

	for _, o := range m.bidOrders {
		if o.OrderID == orderID {
			return o, true
		}
	}

	for _, o := range m.askOrders {
		if o.OrderID == orderID {
			return o, true
		}
	}

	return types.Order{}, false
}

// expireOrdersOnKLineGap cancels all resting orders if the given kline starts more than
// expireOrdersOnGap after the previous kline ended, i.e. the market was closed in between.
func (m *SimplePriceMatching) expireOrdersOnKLineGap(kline types.KLine) {
	if m.expireOrdersOnGap <= 0 || m.lastKLine.EndTime.Time().IsZero() {
		return
	}

	if kline.StartTime.Time().Sub(m.lastKLine.EndTime.Time()) <= m.expireOrdersOnGap {
		return
	}

	m.mu.Lock()
	orders := make([]types.Order, 0, len(m.bidOrders)+len(m.askOrders))
	orders = append(orders, m.bidOrders...)
	orders = append(orders, m.askOrders...)
	m.mu.Unlock()

	for _, o := range orders {
		// keep the expired order, so that the strategy can still query its status.
		// it is stored before CancelOrder emits the order update, so that it is queryable from the update callback.
		expiredOrder := o
		expiredOrder.Status = types.OrderStatusCanceled
		m.closedOrders[o.OrderID] = expiredOrder

		if _, err := m.CancelOrder(o); err != nil {
			// the order was resting a moment ago, so this is a locked balance inconsistency, same as in executeTrade
			panic(errors.Wrapf(err, "unable to expire order %d on kline gap", o.OrderID))
		}
	}
}

func (m *SimplePriceMatching) processKLine(kline types.KLine) {
	// the orders expire at the previous session close, so they are canceled before the clock moves
	m.expireOrdersOnKLineGap(kline)

	m.currentTime = kline.EndTime.Time()

	if m.lastPrice.IsZero() {
		m.lastPrice = kline.Open
	} else {
		if m.lastPrice.Compare(kline.Open) > 0 {
			m.sellToPrice(kline.Open)
		} else {
			m.buyToPrice(kline.Open)
		}
	}

	switch kline.Direction() {
	case types.DirectionDown:
		if kline.High.Compare(kline.Open) >= 0 {
			m.buyToPrice(kline.High)
		}

		// if low is lower than close, sell to low first, and then buy up to close
		if kline.Low.Compare(kline.Close) < 0 {
			m.sellToPrice(kline.Low)
			m.buyToPrice(kline.Close)
		} else {
			m.sellToPrice(kline.Close)
		}

	case types.DirectionUp:
		if kline.Low.Compare(kline.Open) <= 0 {
			m.sellToPrice(kline.Low)
		}

		if kline.High.Compare(kline.Close) > 0 {
			m.buyToPrice(kline.High)
			m.sellToPrice(kline.Close)
		} else {
			m.buyToPrice(kline.Close)
		}
	default: // open == close: the candle still travels to its low and to its high, low first as an up candle does
		wentDown := kline.Low.Compare(kline.Open) < 0
		if wentDown {
			m.sellToPrice(kline.Low)
		}

		if kline.High.Compare(kline.Open) > 0 {
			m.buyToPrice(kline.High)
			m.sellToPrice(kline.Close)
		} else if wentDown {
			m.buyToPrice(kline.Close)
		}

		if m.lastPrice.IsZero() {
			m.buyToPrice(kline.Close)
		}
	}

	m.lastKLine = kline
}

func (m *SimplePriceMatching) shouldFillRestingBuy(o types.Order, price fixedpoint.Value) bool {
	if !m.pessimisticMakerFill {
		return price.Compare(o.Price) <= 0
	}

	return price.Compare(o.Price.Sub(m.Market.TickSize)) <= 0
}

func (m *SimplePriceMatching) shouldFillRestingSell(o types.Order, price fixedpoint.Value) bool {
	if !m.pessimisticMakerFill {
		return price.Compare(o.Price) >= 0
	}

	return price.Compare(o.Price.Add(m.Market.TickSize)) >= 0
}

func (m *SimplePriceMatching) newOrder(o types.SubmitOrder, orderID uint64) types.Order {
	return types.Order{
		OrderID:          orderID,
		SubmitOrder:      o,
		Exchange:         types.ExchangeBacktest,
		Status:           types.OrderStatusNew,
		ExecutedQuantity: fixedpoint.Zero,
		IsWorking:        true,
		CreationTime:     types.Time(m.currentTime),
		UpdateTime:       types.Time(m.currentTime),
	}
}

// isTriggeredMarketOrder reports whether the closed order is a stop market order that was triggered.
// buyToPrice and sellToPrice convert it into a market order, which takes liquidity.
func isTriggeredMarketOrder(o types.Order) bool {
	return o.Type == types.OrderTypeMarket
}

func isTakerOrder(o types.Order) bool {
	if o.AveragePrice.IsZero() {
		return false
	}

	switch o.Side {
	case types.SideTypeBuy:
		return o.AveragePrice.Compare(o.Price) < 0

	case types.SideTypeSell:
		return o.AveragePrice.Compare(o.Price) > 0

	}
	return false
}

func isLimitTakerOrder(o types.SubmitOrder, currentPrice fixedpoint.Value) bool {
	if currentPrice.IsZero() {
		return false
	}

	return o.Type == types.OrderTypeLimit && ((o.Side == types.SideTypeBuy && o.Price.Compare(currentPrice) >= 0) ||
		(o.Side == types.SideTypeSell && o.Price.Compare(currentPrice) <= 0))
}
