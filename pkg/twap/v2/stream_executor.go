package twap

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

var defaultUpdateInterval = time.Minute

// ErrThinOrderBook is returned when the order book is too thin to price an order: a
// side is empty, or has no second price level. It passes as the book fills, so the
// executor logs it as a warning and retries on the next update.
var ErrThinOrderBook = errors.New("order book too thin to price an order")

// DeadlineBehavior is what the executor does once the deadline has passed with
// quantity still unfilled.
type DeadlineBehavior int

const (
	// DeadlineMarketOrder sends the remaining quantity as one market order.
	DeadlineMarketOrder DeadlineBehavior = iota

	// DeadlineStop cancels the open order and finishes, leaving the rest unfilled.
	DeadlineStop
)

// BalanceProvider returns the balances that cap the size of the next order.
type BalanceProvider func(ctx context.Context) (types.BalanceMap, error)

// FixedQuantityExecutor is a TWAP executor that places orders on the exchange using the exchange's stream API.
// It uses a fixed target quantity to place orders.
//
// It runs in one of two modes:
//
//   - standalone (NewFixedQuantityExecutor): it opens a market data stream and a user
//     data stream of its own, and keeps its own position. This is what the
//     `bbgo execute-order` command uses.
//   - session (NewSessionExecutor): it shares the streams of an existing
//     bbgo.ExchangeSession and submits through the caller's GeneralOrderExecutor, so the
//     fills land on the caller's position. Use it to run many executors at once, or to
//     resume an execution from a persisted position.
type FixedQuantityExecutor struct {
	exchange types.Exchange

	// configuration fields

	symbol                        string
	side                          types.SideType
	targetQuantity, sliceQuantity fixedpoint.Value

	// quoteBudget caps the quote amount spent by buys or received by sells; zero means
	// no cap. Executors that share one quote balance need it, since a cap taken from
	// the balance cannot be divided between them.
	quoteBudget fixedpoint.Value

	// updateInterval is a fixed update interval for placing new order
	updateInterval time.Duration

	// delayInterval is the delay interval between each order placement
	delayInterval time.Duration

	// numOfTicks is the number of price ticks behind the best bid to place the order
	numOfTicks int

	// stopPrice is the price limit for the order
	// for buy-orders, the price limit is the maximum price
	// for sell-orders, the price limit is the minimum price
	stopPrice fixedpoint.Value

	// deadlineTime is the deadline time for the order execution
	deadlineTime *time.Time

	// deadlineBehavior is what happens once deadlineTime has passed
	deadlineBehavior DeadlineBehavior

	balanceProvider BalanceProvider

	executionCtx    context.Context
	cancelExecution context.CancelFunc

	userDataStreamCtx    context.Context
	cancelUserDataStream context.CancelFunc

	market           types.Market
	marketDataStream types.Stream

	orderBook *types.StreamOrderBook

	userDataStream types.Stream

	// ownsStreams is true when the executor opened the streams itself, and so connects
	// and closes them. In session mode the session owns them.
	ownsStreams bool

	orderUpdateRateLimit *rate.Limiter

	backend backend

	logger logrus.FieldLogger

	mu sync.Mutex

	userDataStreamConnectC   chan struct{}
	marketDataStreamConnectC chan struct{}
	done                     *DoneSignal
}

func NewFixedQuantityExecutor(
	exchange types.Exchange,
	symbol string,
	market types.Market,
	side types.SideType,
	targetQuantity, sliceQuantity fixedpoint.Value,
) *FixedQuantityExecutor {

	marketDataStream := exchange.NewStream()
	marketDataStream.SetPublicOnly()
	marketDataStream.Subscribe(types.BookChannel, symbol, types.SubscribeOptions{
		Depth: types.DepthLevelMedium,
	})

	orderBook := types.NewStreamBook(symbol, exchange.Name())
	orderBook.BindStream(marketDataStream)

	userDataStream := exchange.NewStream()

	b := newExchangeBackend(exchange, symbol, market)
	b.bindStream(userDataStream)

	e := newExecutor(exchange, symbol, market, side, targetQuantity, sliceQuantity, b)
	e.marketDataStream = marketDataStream
	e.orderBook = orderBook
	e.userDataStream = userDataStream
	e.ownsStreams = true
	e.balanceProvider = exchange.QueryAccountBalances

	b.tradeCollector.OnTrade(func(trade types.Trade, profit fixedpoint.Value, netProfit fixedpoint.Value) {
		e.logger.Debug(trade.String())
	})

	b.activeMakerOrders.OnFilled(e.handleFilledOrder)

	e.marketDataStream.OnConnect(func() {
		e.logger.Debug("market data stream connected")
		close(e.marketDataStreamConnectC)
	})

	// private channels
	e.userDataStream.OnAuth(func() {
		e.logger.Debug("user data stream authenticated")
		close(e.userDataStreamConnectC)
	})

	return e
}

// NewSessionExecutor runs the execution on an existing session: the order book is
// bound to session.MarketDataStream and orders go through orderExecutor, so many
// executors share one pair of stream connections and the fills land on
// orderExecutor's position.
//
// The caller owns the subscriptions: subscribe types.BookChannel for symbol on the
// session before it connects, or resubscribe afterwards. The caller also binds
// orderExecutor (Bind, BindEnvironment) before Start.
//
// Because the remaining quantity is the target less the base of orderExecutor's
// position, an executor given a position restored from a previous run carries on from
// where that run stopped.
func NewSessionExecutor(
	session *bbgo.ExchangeSession,
	orderExecutor *bbgo.GeneralOrderExecutor,
	symbol string,
	market types.Market,
	side types.SideType,
	targetQuantity, sliceQuantity fixedpoint.Value,
) *FixedQuantityExecutor {
	orderBook := types.NewStreamBook(symbol, session.ExchangeName)
	orderBook.BindStream(session.MarketDataStream)

	e := newExecutor(session.Exchange, symbol, market, side, targetQuantity, sliceQuantity, orderExecutor)
	e.marketDataStream = session.MarketDataStream
	e.orderBook = orderBook
	e.userDataStream = session.UserDataStream
	e.ownsStreams = false
	e.balanceProvider = func(ctx context.Context) (types.BalanceMap, error) {
		return session.GetAccount().Balances(), nil
	}

	orderExecutor.ActiveMakerOrders().OnFilled(e.handleFilledOrder)
	return e
}

func newExecutor(
	exchange types.Exchange,
	symbol string,
	market types.Market,
	side types.SideType,
	targetQuantity, sliceQuantity fixedpoint.Value,
	b backend,
) *FixedQuantityExecutor {
	return &FixedQuantityExecutor{
		exchange:       exchange,
		symbol:         symbol,
		side:           side,
		market:         market,
		targetQuantity: targetQuantity,
		sliceQuantity:  sliceQuantity,
		updateInterval: defaultUpdateInterval,
		logger: logrus.WithFields(logrus.Fields{
			"executor": "twapStream",
			"symbol":   symbol,
		}),

		backend: b,
		done:    NewDoneSignal(),

		userDataStreamConnectC:   make(chan struct{}),
		marketDataStreamConnectC: make(chan struct{}),
	}
}

func (e *FixedQuantityExecutor) SetDeadlineTime(t time.Time) {
	e.deadlineTime = &t
}

// SetDeadlineBehavior sets what happens once the deadline has passed; the default is
// DeadlineMarketOrder.
func (e *FixedQuantityExecutor) SetDeadlineBehavior(behavior DeadlineBehavior) {
	e.deadlineBehavior = behavior
}

func (e *FixedQuantityExecutor) SetDelayInterval(delayInterval time.Duration) {
	e.delayInterval = delayInterval
}

func (e *FixedQuantityExecutor) SetUpdateInterval(updateInterval time.Duration) {
	e.updateInterval = updateInterval
}

func (e *FixedQuantityExecutor) SetNumOfTicks(numOfTicks int) {
	e.numOfTicks = numOfTicks
}

func (e *FixedQuantityExecutor) SetStopPrice(price fixedpoint.Value) {
	e.stopPrice = price
}

// SetQuoteBudget caps the quote amount the execution spends (buy) or receives (sell),
// as measured on the position. Zero, the default, means no cap.
func (e *FixedQuantityExecutor) SetQuoteBudget(budget fixedpoint.Value) {
	e.quoteBudget = budget
}

// SetBalanceProvider replaces how the balances that cap each order are read. The
// standalone executor queries the exchange; the session executor reads the session
// account.
func (e *FixedQuantityExecutor) SetBalanceProvider(provider BalanceProvider) {
	e.balanceProvider = provider
}

func (e *FixedQuantityExecutor) SetLogger(logger logrus.FieldLogger) {
	e.logger = logger
}

func (e *FixedQuantityExecutor) SetOrderUpdateRateLimit(rateLimit *rate.Limiter) {
	e.orderUpdateRateLimit = rateLimit
}

// Position is the position the fills of this execution are added to.
func (e *FixedQuantityExecutor) Position() *types.Position {
	return e.backend.Position()
}

// OnTrade registers a callback for each trade of this execution.
func (e *FixedQuantityExecutor) OnTrade(cb func(trade types.Trade, profit, netProfit fixedpoint.Value)) {
	e.backend.TradeCollector().OnTrade(cb)
}

func (e *FixedQuantityExecutor) connectMarketData(ctx context.Context) {
	e.logger.Debugf("connecting market data stream...")
	if err := e.marketDataStream.Connect(ctx); err != nil {
		e.logger.WithError(err).Errorf("market data stream connect error")
	}
}

func (e *FixedQuantityExecutor) connectUserData(ctx context.Context) {
	e.logger.Debugf("connecting user data stream...")
	if err := e.userDataStream.Connect(ctx); err != nil {
		e.logger.WithError(err).Errorf("user data stream connect error")
	}
}

func (e *FixedQuantityExecutor) handleFilledOrder(order types.Order) {
	e.logger.Infof("order filled: %s", order.String())

	// filled event triggers the order removal from the active order store
	// we need to ensure we received every order update event before the execution is done.
	e.cancelContextIfTargetQuantityFilled()
}

// cancelContextIfTargetQuantityFilled ends the execution once the target quantity is
// filled or the quote budget is used up, and reports whether it did.
func (e *FixedQuantityExecutor) cancelContextIfTargetQuantityFilled() bool {
	// ensure that the trades are processed
	e.backend.TradeCollector().Process()

	// now get the base quantity from the position
	base := e.backend.Position().GetBase()

	if base.Abs().Sub(e.targetQuantity).Compare(e.market.MinQuantity.Neg()) >= 0 {
		e.logger.Infof("position is filled with target quantity, canceling the order execution context")
		e.cancelExecution()
		return true
	}

	if e.isQuoteBudgetExhausted() {
		e.logger.Infof("quote budget %s is used up, canceling the order execution context", e.quoteBudget.String())
		e.cancelExecution()
		return true
	}

	return false
}

// remainingQuoteBudget is the quote amount left to spend, or zero with ok == false when
// there is no budget.
func (e *FixedQuantityExecutor) remainingQuoteBudget() (remaining fixedpoint.Value, ok bool) {
	if e.quoteBudget.Sign() <= 0 {
		return fixedpoint.Zero, false
	}

	used := e.backend.Position().GetQuote().Abs()
	return e.quoteBudget.Sub(used), true
}

func (e *FixedQuantityExecutor) isQuoteBudgetExhausted() bool {
	remaining, ok := e.remainingQuoteBudget()
	if !ok {
		return false
	}

	// what is left must still buy an order the market accepts
	return remaining.Compare(e.market.MinNotional) < 0
}

func (e *FixedQuantityExecutor) cancelActiveOrders(ctx context.Context) error {
	// ActiveOrderBook.GracefulCancel calls the exchange even when there is nothing to
	// cancel; skip that, since many executors finish together in session mode
	if e.backend.ActiveMakerOrders().NumOfOrders() == 0 {
		return nil
	}

	gracefulCtx, gracefulCancel := context.WithTimeout(ctx, gracefulCancelTimeout)
	defer gracefulCancel()
	return e.backend.GracefulCancel(gracefulCtx)
}

func (e *FixedQuantityExecutor) isDeadlineStop() bool {
	return e.deadlineBehavior == DeadlineStop && e.isDeadlineExceeded()
}

func (e *FixedQuantityExecutor) orderUpdater(ctx context.Context) {
	defer func() {
		// the execution context is canceled by now, so cancel the open orders on a
		// context of their own
		if err := e.cancelActiveOrders(context.Background()); err != nil {
			e.logger.WithError(err).Error("cancel active orders error")
		}

		if e.ownsStreams {
			e.cancelUserDataStream()
		}

		e.done.Emit()
	}()

	// a ticker, not a timer: the periodic update must keep firing when the order book
	// is quiet, or a deadline would never be noticed
	ticker := time.NewTicker(e.updateInterval)
	defer ticker.Stop()

	monitor := bbgo.NewBboMonitor()

	for {
		select {
		case <-ctx.Done():
			return

		case <-e.orderBook.C:
			if e.isDeadlineStop() {
				e.logger.Infof("deadline %s passed, stopping the execution", e.deadlineTime)
				return
			}

			changed := monitor.UpdateFromBook(e.orderBook)
			if !changed {
				continue
			}

			// orderBook.C sends a signal when any price or quantity changes in the order book
			if e.cancelContextIfTargetQuantityFilled() {
				return
			}

			e.logger.Debugf("%s order book changed, checking order...", e.symbol)

			e.logUpdateError(e.updateOrder(ctx))

		case <-ticker.C:
			if e.isDeadlineStop() {
				e.logger.Infof("deadline %s passed, stopping the execution", e.deadlineTime)
				return
			}

			changed := monitor.UpdateFromBook(e.orderBook)
			if !changed {
				continue
			}

			if e.cancelContextIfTargetQuantityFilled() {
				return
			}

			e.logUpdateError(e.updateOrder(ctx))
		}
	}
}

// logUpdateError logs a failed order update: a thin order book as a warning, since it
// passes on its own, anything else as an error.
func (e *FixedQuantityExecutor) logUpdateError(err error) {
	switch {
	case err == nil:
	case errors.Is(err, ErrThinOrderBook):
		e.logger.WithError(err).Warnf("%s order update skipped", e.symbol)
	default:
		e.logger.WithError(err).Errorf("%s order update failed", e.symbol)
	}
}

func (e *FixedQuantityExecutor) updateOrder(ctx context.Context) error {
	if e.orderUpdateRateLimit != nil && !e.orderUpdateRateLimit.Allow() {
		e.logger.Debugf("rate limit exceeded, skip updating order")
		return nil
	}

	book := e.orderBook.Copy()
	sideBook := book.SideBook(e.side)

	first, ok := sideBook.First()
	if !ok {
		return fmt.Errorf("%w: empty %s %s side book", ErrThinOrderBook, e.symbol, e.side)
	}

	// if there is no gap between the first price entry and the second price entry
	second, ok := sideBook.Second()
	if !ok {
		return fmt.Errorf("%w: no second price on the %s %s side book, can not update", ErrThinOrderBook, e.symbol, e.side)
	}

	tickSize := e.market.TickSize
	numOfTicks := fixedpoint.NewFromInt(int64(e.numOfTicks))
	tickSpread := tickSize.Mul(numOfTicks)

	activeMakerOrders := e.backend.ActiveMakerOrders()

	// check and see if we need to cancel the existing active orders
	for activeMakerOrders.NumOfOrders() > 0 {
		orders := activeMakerOrders.Orders()
		if len(orders) > 1 {
			e.logger.Warnf("found more than 1 %s open orders on the orderbook", e.symbol)
		}

		// get the first active order
		order := orders[0]
		orderPrice := order.Price
		// quantity := fixedpoint.NewFromFloat(order.Quantity)

		remainingQuantity := order.Quantity.Sub(order.ExecutedQuantity)
		if remainingQuantity.Compare(e.market.MinQuantity) <= 0 {
			e.logger.Debugf("order remaining quantity %s is less than the market minimal quantity %s, skip updating order", remainingQuantity.String(), e.market.MinQuantity.String())
			return nil
		}

		// if the first bid price or first ask price is the same to the current active order
		// we should skip updating the order
		// DO NOT UPDATE IF:
		//   tickSpread > 0 AND current order price == second price + tickSpread
		//   current order price == first price
		e.logger.Debugf("orderPrice = %s, best price = %s, second level price = %s, tickSpread = %s",
			orderPrice.String(),
			first.Price.String(),
			second.Price.String(),
			tickSpread.String())

		switch e.side {
		case types.SideTypeBuy:
			if tickSpread.Sign() > 0 && orderPrice.Compare(second.Price.Add(tickSpread)) == 0 {
				e.logger.Debugf("the current order is already a tick above the second bid price, at %s, skip update", orderPrice.String())
				return nil
			} else if orderPrice.Compare(first.Price) == 0 {
				e.logger.Debugf("the current order is already on the best bid price %s, skip update", orderPrice.String())
				return nil
			}

		case types.SideTypeSell:
			if tickSpread.Sign() > 0 && orderPrice.Compare(second.Price.Sub(tickSpread)) == 0 {
				e.logger.Debugf("the current order is already a tick below the second ask price, at %s, skip update", orderPrice.String())
				return nil
			} else if orderPrice.Compare(first.Price) == 0 {
				e.logger.Debugf("the current order is already on the best ask price %s, skip update", orderPrice.String())
				return nil
			}
		}

		if err := e.cancelActiveOrders(ctx); err != nil {
			e.logger.Warnf("cancel active orders error: %v", err)
		}
	}

	e.backend.TradeCollector().Process()

	if e.delayInterval > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(e.delayInterval):
		}
	}

	orderForm, err := e.generateOrder()
	if err != nil {
		return err
	} else if orderForm == nil {
		return nil
	}

	return e.submitOrder(ctx, *orderForm)
}

func (e *FixedQuantityExecutor) submitOrder(ctx context.Context, orderForm types.SubmitOrder) error {
	_, err := e.backend.SubmitOrders(ctx, orderForm)
	return err
}

func (e *FixedQuantityExecutor) getNewPrice() (fixedpoint.Value, error) {
	newPrice := fixedpoint.Zero
	book := e.orderBook.Copy()
	sideBook := book.SideBook(e.side)

	first, ok := sideBook.First()
	if !ok {
		return newPrice, fmt.Errorf("%w: empty %s %s side book", ErrThinOrderBook, e.symbol, e.side)
	}

	newPrice = first.Price
	spread, ok := book.Spread()
	if !ok {
		return newPrice, fmt.Errorf("%w: can not calculate the %s spread, the bid or the ask side is empty", ErrThinOrderBook, e.symbol)
	}

	tickSize := e.market.TickSize
	tickSpread := tickSize.Mul(fixedpoint.NewFromInt(int64(e.numOfTicks)))
	if spread.Compare(tickSize) > 0 {
		// there is a gap in the spread
		tickSpread = fixedpoint.Min(tickSpread, spread.Sub(tickSize))
		switch e.side {
		case types.SideTypeSell:
			newPrice = newPrice.Sub(tickSpread)
		case types.SideTypeBuy:
			newPrice = newPrice.Add(tickSpread)
		}
	}

	if e.stopPrice.Sign() > 0 {
		switch e.side {
		case types.SideTypeSell:
			if newPrice.Compare(e.stopPrice) < 0 {
				e.logger.Infof("%s order price %s is lower than the stop sell price %s, setting order price to the stop sell price %s",
					e.symbol,
					newPrice.String(),
					e.stopPrice.String(),
					e.stopPrice.String())
				newPrice = e.stopPrice
			}

		case types.SideTypeBuy:
			if newPrice.Compare(e.stopPrice) > 0 {
				e.logger.Infof("%s order price %s is higher than the stop buy price %s, setting order price to the stop buy price %s",
					e.symbol,
					newPrice.String(),
					e.stopPrice.String(),
					e.stopPrice.String())
				newPrice = e.stopPrice
			}
		}
	}

	return newPrice, nil
}

func (e *FixedQuantityExecutor) getRemainingQuantity() fixedpoint.Value {
	base := e.backend.Position().GetBase()
	return e.targetQuantity.Sub(base.Abs())
}

func (e *FixedQuantityExecutor) isDeadlineExceeded() bool {
	if e.deadlineTime != nil && !e.deadlineTime.IsZero() {
		return time.Since(*e.deadlineTime) > 0
	}

	return false
}

func (e *FixedQuantityExecutor) calculateNewOrderQuantity(price fixedpoint.Value) (fixedpoint.Value, error) {
	minQuantity := e.market.MinQuantity
	remainingQuantity := e.getRemainingQuantity()

	if remainingQuantity.Sign() <= 0 {
		e.cancelExecution()
		return fixedpoint.Zero, nil
	}

	if remainingQuantity.Compare(minQuantity) < 0 {
		e.logger.Warnf("can not continue placing orders, the remaining quantity %s is less than the min quantity %s", remainingQuantity.String(), minQuantity.String())

		e.cancelExecution()
		return fixedpoint.Zero, nil
	}

	// the quote budget caps the order like the remaining quantity does
	if remainingQuote, ok := e.remainingQuoteBudget(); ok {
		if remainingQuote.Compare(e.market.MinNotional) < 0 {
			e.logger.Infof("the remaining quote budget %s is less than the min notional %s, stopping", remainingQuote.String(), e.market.MinNotional.String())
			e.cancelExecution()
			return fixedpoint.Zero, nil
		}

		remainingQuantity = fixedpoint.Min(remainingQuantity, e.market.TruncateQuantity(remainingQuote.Div(price)))
	}

	// if deadline exceeded, we should return the remaining quantity
	if e.isDeadlineExceeded() {
		return remainingQuantity, nil
	}

	// when slice = 1000, if we only have 998, we should adjust our quantity to 998
	orderQuantity := fixedpoint.Min(e.sliceQuantity, remainingQuantity)

	// if the remaining quantity in the next round is not enough, we should merge the remaining quantity into this round
	// if there are rest slices
	nextRemainingQuantity := remainingQuantity.Sub(e.sliceQuantity)

	// exactly the min quantity is merged as well: cancelContextIfTargetQuantityFilled takes it as filled
	if nextRemainingQuantity.Sign() > 0 &&
		(nextRemainingQuantity.Compare(e.market.MinQuantity) <= 0 || e.market.IsDustQuantity(nextRemainingQuantity, price)) {
		orderQuantity = remainingQuantity
	}

	orderQuantity = e.market.AdjustQuantityByMinNotional(orderQuantity, price)
	return orderQuantity, nil
}

func (e *FixedQuantityExecutor) generateOrder() (*types.SubmitOrder, error) {
	newPrice, err := e.getNewPrice()
	if err != nil {
		return nil, err
	}

	orderQuantity, err := e.calculateNewOrderQuantity(newPrice)
	if err != nil {
		return nil, err
	} else if orderQuantity.IsZero() {
		return nil, nil
	}

	balances, err := e.balanceProvider(e.executionCtx)
	if err != nil {
		return nil, err
	}

	switch e.side {
	case types.SideTypeSell:
		// check base balance for sell, try to sell as more as possible
		if b, ok := balances[e.market.BaseCurrency]; ok {
			orderQuantity = fixedpoint.Min(b.Available, orderQuantity)
		}

	case types.SideTypeBuy:
		// check quote balance for buy, try to buy as more as possible
		if b, ok := balances[e.market.QuoteCurrency]; ok {
			orderQuantity = e.market.AdjustQuantityByMaxAmount(orderQuantity, newPrice, b.Available)
		}
	}

	if e.isDeadlineExceeded() && e.deadlineBehavior == DeadlineMarketOrder {
		return &types.SubmitOrder{
			Symbol:   e.symbol,
			Side:     e.side,
			Type:     types.OrderTypeMarket,
			Quantity: orderQuantity,
			Market:   e.market,
		}, nil
	}

	return &types.SubmitOrder{
		Symbol:      e.symbol,
		Side:        e.side,
		Type:        types.OrderTypeLimitMaker,
		Quantity:    orderQuantity,
		Price:       newPrice,
		Market:      e.market,
		TimeInForce: types.TimeInForceGTC,
	}, nil
}

func (e *FixedQuantityExecutor) Start(ctx context.Context) error {
	if e.executionCtx != nil {
		return errors.New("executionCtx is not nil, you can't start the executor twice")
	}

	e.executionCtx, e.cancelExecution = context.WithCancel(ctx)

	if !e.ownsStreams {
		// the session's streams are already connected, or will be by the session;
		// the order updater prices as soon as the first book snapshot arrives
		e.logger.Infof("starting the %s %s execution of %s on the session streams", e.symbol, e.side, e.targetQuantity.String())
		go e.orderUpdater(e.executionCtx) //nolint:contextcheck // executionCtx is derived from ctx above
		return nil
	}

	e.userDataStreamCtx, e.cancelUserDataStream = context.WithCancel(ctx)

	go e.connectMarketData(e.executionCtx)
	go e.connectUserData(e.userDataStreamCtx)

	e.logger.Debugf("waiting for connections ready...")

	if err := e.WaitForConnection(ctx); err != nil {
		e.cancelExecution()
		return err
	}

	e.logger.Infof("connections ready, starting the %s %s execution of %s", e.symbol, e.side, e.targetQuantity.String())

	go e.orderUpdater(e.executionCtx)
	return nil
}

func (e *FixedQuantityExecutor) WaitForConnection(ctx context.Context) error {
	if !selectSignalOrTimeout(ctx, e.marketDataStreamConnectC, 10*time.Second) {
		return fmt.Errorf("market data stream connection timeout")
	}

	if !selectSignalOrTimeout(ctx, e.userDataStreamConnectC, 10*time.Second) {
		return fmt.Errorf("user data stream connection timeout")
	}

	return nil
}

// Done returns a channel that emits a signal when the execution is done.
func (e *FixedQuantityExecutor) Done() <-chan struct{} {
	return e.done.Chan()
}

// Shutdown stops the execution
// If we call this method, it means the execution is still running,
// We need it to:
// 1. Stop the order updater (by using the execution context)
// 2. The order updater cancels all open orders and closes the user data stream
func (e *FixedQuantityExecutor) Shutdown(shutdownCtx context.Context) {
	e.backend.TradeCollector().Process()

	e.mu.Lock()
	if e.cancelExecution != nil {
		e.cancelExecution()
	}
	e.mu.Unlock()

	for {
		select {

		case <-shutdownCtx.Done():
			return

		case <-e.done.Chan():
			return

		}
	}
}

func selectSignalOrTimeout(ctx context.Context, c chan struct{}, timeout time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(timeout):
		return false
	case <-c:
		return true
	}
}
