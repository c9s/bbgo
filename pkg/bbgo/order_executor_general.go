package bbgo

import (
	"context"
	"fmt"
	"strings"

	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
	"go.uber.org/multierr"

	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/exchange/retry"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/util/backoff"
)

var ErrExceededSubmitOrderRetryLimit = errors.New("exceeded submit order retry limit")

// quantityReduceDelta is used to modify the order to submit, especially for the market order
var quantityReduceDelta = fixedpoint.NewFromFloat(0.005)

// submitOrderRetryLimit is used when SubmitOrder failed, we will re-submit the order.
// This is for the maximum retries
const submitOrderRetryLimit = 5

// BaseOrderExecutor provides the common accessors for order executor
type BaseOrderExecutor struct {
	exchange          types.Exchange
	session           *ExchangeSession
	activeMakerOrders *ActiveOrderBook
	orderStore        *core.OrderStore
}

func (e *BaseOrderExecutor) OrderStore() *core.OrderStore {
	return e.orderStore
}

func (e *BaseOrderExecutor) ActiveMakerOrders() *ActiveOrderBook {
	return e.activeMakerOrders
}

// GracefulCancel cancels all active maker orders if orders are not given, otherwise cancel all the given orders
func (e *BaseOrderExecutor) GracefulCancel(ctx context.Context, orders ...types.Order) error {
	if err := e.activeMakerOrders.GracefulCancel(ctx, e.exchange, orders...); err != nil {
		return errors.Wrap(err, "graceful cancel order error")
	}

	return nil
}

// GeneralOrderExecutor implements the general order executor for strategy
type GeneralOrderExecutor struct {
	BaseOrderExecutor

	symbol             string
	strategy           string
	strategyInstanceID string
	position           *types.Position
	tradeCollector     *core.TradeCollector

	logger log.FieldLogger

	marginBaseMaxBorrowable, marginQuoteMaxBorrowable fixedpoint.Value

	maxRetries    uint
	disableNotify bool

	// executionFeed is the execution feed the executor is bound to, if any: the session's feed, or the
	// feed Bind built for the stream it was given.
	executionFeed *core.ExecutionFeed
}

// NewGeneralOrderExecutor allocates a GeneralOrderExecutor
// which has its own order store, trade collector
func NewGeneralOrderExecutor(
	session *ExchangeSession,
	symbol, strategy, strategyInstanceID string,
	position *types.Position,
) *GeneralOrderExecutor {
	// Always update the position fields
	position.Strategy = strategy
	position.StrategyInstanceID = strategyInstanceID

	orderStore := core.NewOrderStore(symbol)

	executor := &GeneralOrderExecutor{
		BaseOrderExecutor: BaseOrderExecutor{
			session:           session,
			exchange:          session.Exchange,
			activeMakerOrders: NewActiveOrderBook(symbol),
			orderStore:        orderStore,
		},

		symbol:             symbol,
		strategy:           strategy,
		strategyInstanceID: strategyInstanceID,
		position:           position,
		tradeCollector:     core.NewTradeCollector(symbol, position, orderStore),
	}

	// When it's futures trading, we disable the order filter in trade collector
	// because in futures trading, there could be trades not from bot submitted orders,
	// e.g., liquidation trades, trades from the mobile apps
	// so we need to process all trades directly
	if session.Futures {
		executor.tradeCollector.DisableOrderFilter(true)
	}

	if executor.position != nil && session.Margin {
		market := executor.position.Market
		marginInfoUpdater := session.GetMarginInfoUpdater()
		if marginInfoUpdater != nil {
			marginInfoUpdater.AddBorrowableAssets(market.BaseCurrency, market.QuoteCurrency)
			marginInfoUpdater.OnMaxBorrowable(func(asset string, amount fixedpoint.Value) {
				switch asset {
				case market.BaseCurrency:
					log.Infof("updating margin base asset %s max borrowable amount: %f", asset, amount.Float64())
					executor.marginBaseMaxBorrowable = amount
				case market.QuoteCurrency:
					log.Infof("updating margin quote asset %s max borrowable amount: %f", asset, amount.Float64())
					executor.marginQuoteMaxBorrowable = amount
				default:
				}
			})
		}
	}

	return executor
}

func (e *GeneralOrderExecutor) DisableNotify() {
	e.disableNotify = true
}

func (e *GeneralOrderExecutor) SetMaxRetries(maxRetries uint) {
	e.maxRetries = maxRetries
}

func (e *GeneralOrderExecutor) BindEnvironment(environ *Environment) {
	e.tradeCollector.OnProfit(func(trade types.Trade, profit *types.Profit) {
		environ.RecordPosition(e.position, trade, profit)
	})
}

func (e *GeneralOrderExecutor) BindTradeStats(tradeStats *types.TradeStats) {
	e.tradeCollector.OnProfit(func(trade types.Trade, profit *types.Profit) {
		if profit == nil {
			return
		}

		tradeStats.Add(profit)
	})
}

func (e *GeneralOrderExecutor) BindProfitStats(profitStats *types.ProfitStats) {
	e.tradeCollector.OnProfit(func(trade types.Trade, profit *types.Profit) {
		profitStats.AddTrade(trade)
		if profit == nil {
			return
		}

		profitStats.AddProfit(*profit)

		if !e.disableNotify {
			Notify(profit)
			Notify(profitStats)
		}
	})
}

// Bind binds the executor's active order book, order store and trade collector to a user data stream.
//
// An optional stream may be given. Without one (or with nil), the session's binding is used: the
// session's execution feed when it is enabled, otherwise the session's UserDataStream. A given stream
// is not merged into the session's execution feed, which only follows the session's UserDataStream.
// Instead, when the session enables the execution feed, Bind builds a dedicated feed for the given
// stream, with the session's ExecutionFeedConfig, and binds the executor to it. The dedicated feed's
// REST polling starts when the stream starts and stops when the stream is closed.
// The given stream must be a private stream. Passing more than one stream or a public-only stream
// is a programming error and panics.
//
// Bind only registers the handlers; it does not connect any stream. The session's UserDataStream is
// connected by the session, but a stream passed to Bind is not: the caller is responsible for
// connecting it, otherwise the executor receives no order or trade updates. Call Bind before
// connecting the stream, so that the dedicated feed sees the stream start.
func (e *GeneralOrderExecutor) Bind(stream ...types.Stream) {
	if len(stream) > 1 {
		panic(fmt.Sprintf("GeneralOrderExecutor.Bind: expect at most one stream, got %d", len(stream)))
	}

	var orderSource types.OrderUpdateSource = e.session.UserDataStream
	var tradeSource types.TradeUpdateSource = e.session.UserDataStream
	if len(stream) == 1 && stream[0] != nil {
		userDataStream := stream[0]
		if userDataStream.GetPublicOnly() {
			panic("GeneralOrderExecutor.Bind: the given stream is public-only, a private user data stream is required")
		}

		orderSource = userDataStream
		tradeSource = userDataStream

		// the session's feed being set means the session enables the execution feed
		if e.session.ExecutionFeed() != nil {
			var config core.ExecutionFeedConfig
			if e.session.ExecutionFeedConfig != nil {
				config = *e.session.ExecutionFeedConfig
			}

			history, _ := e.session.Exchange.(types.ExchangeTradeHistoryService)
			feed := core.NewExecutionFeed(e.session.Name, e.session.ExchangeName, history, config)
			orderQuery, _ := e.session.Exchange.(types.ExchangeOrderQueryService)
			feed.EnableOrderReconciliation(e.session.Exchange, orderQuery)
			feed.BindStream(userDataStream)
			feed.Watch(e.symbol)
			userDataStream.OnStart(func() {
				go feed.Run(streamContext(userDataStream))
			})

			e.executionFeed = feed
			orderSource = feed
			tradeSource = feed
		}
	} else if feed := e.session.ExecutionFeed(); feed != nil {
		// the execution feed, when the session enables it, delivers each trade and
		// each order state change once, including the ones the stream missed
		feed.Watch(e.symbol)
		e.executionFeed = feed
		orderSource = feed
		tradeSource = feed
	}

	e.activeMakerOrders.BindStream(orderSource)
	e.orderStore.BindStream(orderSource)

	if !e.disableNotify {
		// trade notify
		e.tradeCollector.OnTrade(func(trade types.Trade, profit, netProfit fixedpoint.Value) {
			Notify(trade)
		})

		e.tradeCollector.OnPositionUpdate(func(position *types.Position) {
			Notify(position)
		})
	}

	e.tradeCollector.BindStream(tradeSource)
}

// streamContext returns a context that is cancelled when the stream is closed. A stream that does not
// report its closing gets a context that lives as long as the process.
func streamContext(stream types.Stream) context.Context {
	closer, ok := stream.(interface{ Done() <-chan struct{} })
	if !ok || closer.Done() == nil {
		log.Warnf("stream %T does not report its closing, its execution feed polls until the process exits", stream)
		return context.Background()
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-closer.Done()
		cancel()
	}()
	return ctx
}

// CancelOrders cancels the given order objects directly
func (e *GeneralOrderExecutor) CancelOrders(ctx context.Context, orders ...types.Order) error {
	err := e.session.Exchange.CancelOrders(ctx, orders...)
	if err != nil { // Retry once
		err = e.session.Exchange.CancelOrders(ctx, orders...)
	}
	return err
}

func (e *GeneralOrderExecutor) SetLogger(logger log.FieldLogger) {
	e.logger = logger
}

func (e *GeneralOrderExecutor) SubmitOrders(
	ctx context.Context, submitOrders ...types.SubmitOrder,
) (types.OrderSlice, error) {
	formattedOrders, err := e.session.FormatOrders(submitOrders)
	if err != nil {
		return nil, err
	}

	feed := e.executionFeed
	if feed == nil {
		feed = e.session.ExecutionFeed()
	}
	orderCreateCallback := func(createdOrder types.Order) {
		e.orderStore.Add(createdOrder)
		e.activeMakerOrders.Add(createdOrder)

		// let the feed reconcile the order even if the stream misses its updates
		if feed != nil {
			feed.TrackSubmittedOrder(createdOrder)
		}
	}

	defer e.tradeCollector.Process()

	if e.maxRetries == 0 {
		createdOrders, _, err := BatchPlaceOrder(ctx, e.session.Exchange, orderCreateCallback, formattedOrders...)
		return createdOrders, err
	}

	createdOrders, _, err := BatchRetryPlaceOrder(ctx, e.session.Exchange, nil, orderCreateCallback, e.logger, formattedOrders...)
	return createdOrders, err
}

type OpenPositionOptions struct {
	// Long is for open a long position
	// Long or Short must be set, avoid loading it from the config file
	// it should be set from the strategy code
	Long bool `json:"-" yaml:"-"`

	// Short is for open a short position
	// Long or Short must be set
	Short bool `json:"-" yaml:"-"`

	// Leverage is used for leveraged position and account
	// Leverage is not effected when using non-leverage spot account
	Leverage fixedpoint.Value `json:"leverage,omitempty" modifiable:"true"`

	// Quantity will be used first, it will override the leverage if it's given
	Quantity fixedpoint.Value `json:"quantity,omitempty" modifiable:"true"`

	// LimitOrder set to true to open a position with a limit order
	// default is false, and will send MarketOrder
	LimitOrder bool `json:"limitOrder,omitempty" modifiable:"true"`

	// LimitOrderTakerRatio is used when LimitOrder = true, it adjusts the price of the limit order with a ratio.
	// So you can ensure that the limit order can be a taker order. Higher the ratio, higher the chance it could be a taker order.
	//
	// limitOrderTakerRatio is the price ratio to adjust your limit order as a taker order. e.g., 0.1%
	// for sell order, 0.1% ratio means your final price = price * (1 - 0.1%)
	// for buy order, 0.1% ratio means your final price = price * (1 + 0.1%)
	// this is only enabled when the limitOrder option set to true
	LimitOrderTakerRatio fixedpoint.Value `json:"limitOrderTakerRatio,omitempty"`

	Price fixedpoint.Value `json:"-" yaml:"-"`
	Tags  []string         `json:"-" yaml:"-"`
}

func (e *GeneralOrderExecutor) reduceQuantityAndSubmitOrder(
	ctx context.Context, price fixedpoint.Value, submitOrder types.SubmitOrder,
) (types.OrderSlice, error) {
	var err error
	for i := 0; i < submitOrderRetryLimit; i++ {
		q := submitOrder.Quantity.Mul(fixedpoint.One.Sub(quantityReduceDelta))
		if !e.session.Futures && !e.session.Margin {
			if submitOrder.Side == types.SideTypeSell {
				if baseBalance, ok := e.session.GetAccount().Balance(e.position.Market.BaseCurrency); ok {
					q = fixedpoint.Min(q, baseBalance.Available)
				}
			} else {
				if quoteBalance, ok := e.session.GetAccount().Balance(e.position.Market.QuoteCurrency); ok {
					q = fixedpoint.Min(q, quoteBalance.Available.Div(price))
				}
			}
		}
		log.Warnf("retrying order, adjusting order quantity: %v -> %v", submitOrder.Quantity, q)

		submitOrder.Quantity = q
		if e.position.Market.IsDustQuantity(submitOrder.Quantity, price) {
			return nil, types.NewZeroAssetError(fmt.Errorf("dust quantity, quantity = %f, price = %f", submitOrder.Quantity.Float64(), price.Float64()))
		}

		createdOrder, err2 := e.SubmitOrders(ctx, submitOrder)
		if err2 != nil {
			// collect the error object
			err = multierr.Append(err, err2)
			continue
		}

		log.Infof("created order: %+v", createdOrder)
		return createdOrder, nil
	}

	return nil, multierr.Append(ErrExceededSubmitOrderRetryLimit, err)
}

// Create new submitOrder from OpenPositionOptions.
// @param ctx: golang context type.
// @param options: OpenPositionOptions to control the generated SubmitOrder in a higher level way. Notice that the Price in options will be updated as the submitOrder price.
// @return *types.SubmitOrder: SubmitOrder with calculated quantity and price.
// @return error: Error message.
func (e *GeneralOrderExecutor) NewOrderFromOpenPosition(
	ctx context.Context, options *OpenPositionOptions,
) (*types.SubmitOrder, error) {
	price := options.Price
	submitOrder := types.SubmitOrder{
		Symbol:           e.position.Symbol,
		Type:             types.OrderTypeMarket,
		MarginSideEffect: types.SideEffectTypeMarginBuy,
		Tag:              strings.Join(options.Tags, ","),
	}

	baseBalance, _ := e.session.GetAccount().Balance(e.position.Market.BaseCurrency)

	// FIXME: fix the max quote borrowing checking
	// quoteBalance, _ := e.session.Account.Balance(e.position.Market.QuoteCurrency)

	if !options.LimitOrderTakerRatio.IsZero() {
		if options.Price.IsZero() {
			return nil, fmt.Errorf("OpenPositionOptions.Price is zero, can not adjust limit taker order price, options given: %+v", options)
		}

		if options.Long {
			// use higher price to buy (this ensures that our order will be filled)
			price = price.Mul(one.Add(options.LimitOrderTakerRatio))
			options.Price = price
		} else if options.Short {
			// use lower price to sell (this ensures that our order will be filled)
			price = price.Mul(one.Sub(options.LimitOrderTakerRatio))
			options.Price = price
		}
	}

	if options.LimitOrder {
		submitOrder.Type = types.OrderTypeLimit
		submitOrder.Price = price
	}

	quantity := options.Quantity

	if options.Long {
		if quantity.IsZero() {
			quoteQuantity, err := CalculateQuoteQuantity(ctx, e.session, e.position.QuoteCurrency, options.Leverage)
			if err != nil {
				return nil, err
			}

			if price.IsZero() {
				return nil, errors.New("unable to calculate quantity: zero price given")
			}

			quantity = quoteQuantity.Div(price)
		}

		if e.position.Market.IsDustQuantity(quantity, price) {
			log.Errorf("can not submit order: dust quantity, quantity = %f, price = %f", quantity.Float64(), price.Float64())
			return nil, nil
		}

		quoteQuantity := quantity.Mul(price)
		if e.session.Margin && !e.marginQuoteMaxBorrowable.IsZero() && quoteQuantity.Compare(e.marginQuoteMaxBorrowable) > 0 {
			log.Warnf("adjusting quantity %f according to the max margin quote borrowable amount: %f", quantity.Float64(), e.marginQuoteMaxBorrowable.Float64())
			quantity = AdjustQuantityByMaxAmount(quantity, price, e.marginQuoteMaxBorrowable)
		}

		submitOrder.Side = types.SideTypeBuy
		submitOrder.Quantity = quantity

		return &submitOrder, nil
	} else if options.Short {
		if quantity.IsZero() {
			var err error
			quantity, err = CalculateBaseQuantity(e.session, e.position.Market, price, quantity, options.Leverage)
			if err != nil {
				return nil, err
			}
		}
		if e.position.Market.IsDustQuantity(quantity, price) {
			log.Warnf("dust quantity: %v", quantity)
			return nil, nil
		}

		if e.session.Margin && !e.marginBaseMaxBorrowable.IsZero() && quantity.Sub(baseBalance.Available).Compare(e.marginBaseMaxBorrowable) > 0 {
			log.Warnf("adjusting %f quantity according to the max margin base borrowable amount: %f", quantity.Float64(), e.marginBaseMaxBorrowable.Float64())
			// quantity = fixedpoint.Min(quantity, e.marginBaseMaxBorrowable)
			quantity = baseBalance.Available.Add(e.marginBaseMaxBorrowable)
		}

		submitOrder.Side = types.SideTypeSell
		submitOrder.Quantity = quantity

		return &submitOrder, nil
	}

	return nil, errors.New("options Long or Short must be set")
}

// OpenPosition sends the orders generated from OpenPositionOptions to the exchange by calling SubmitOrders or reduceQuantityAndSubmitOrder.
// @param ctx: golang context type.
// @param options: OpenPositionOptions to control the generated SubmitOrder in a higher level way. Notice that the Price in options will be updated as the submitOrder price.
// @return types.OrderSlice: Created orders with information from exchange.
// @return error: Error message.
func (e *GeneralOrderExecutor) OpenPosition(
	ctx context.Context, options OpenPositionOptions,
) (types.OrderSlice, error) {
	if e.position.IsClosing() {
		return nil, errors.Wrap(ErrPositionAlreadyClosing, "unable to open position")
	}

	submitOrder, err := e.NewOrderFromOpenPosition(ctx, &options)
	if err != nil {
		return nil, err
	}

	if submitOrder == nil {
		return nil, nil
	}

	price := options.Price

	side := "long"
	if submitOrder.Side == types.SideTypeSell {
		side = "short"
	}

	Notify("Opening %s %s position with quantity %f at price %f", e.position.Symbol, side, submitOrder.Quantity.Float64(), price.Float64())

	createdOrder, err := e.SubmitOrders(ctx, *submitOrder)
	if err == nil {
		return createdOrder, nil
	}

	log.WithError(err).Errorf("unable to submit order: %v", err)
	log.Infof("reduce quantity and retry order")
	return e.reduceQuantityAndSubmitOrder(ctx, price, *submitOrder)
}

// GracefulCancelActiveOrderBook cancels the orders from the active orderbook.
func (e *GeneralOrderExecutor) GracefulCancelActiveOrderBook(ctx context.Context, activeOrders *ActiveOrderBook) error {
	if activeOrders.NumOfOrders() == 0 {
		return nil
	}

	defer e.tradeCollector.Process()

	op := func() error { return activeOrders.GracefulCancel(ctx, e.session.Exchange) }
	return backoff.RetryGeneral(ctx, op)
}

// GracefulCancel cancels all active maker orders if orders are not given, otherwise cancel all the given orders
func (e *GeneralOrderExecutor) GracefulCancel(ctx context.Context, orders ...types.Order) error {
	if err := e.activeMakerOrders.GracefulCancel(ctx, e.session.Exchange, orders...); err != nil {
		return errors.Wrap(err, "graceful cancel error")
	}

	return nil
}

var ErrPositionAlreadyClosing = errors.New("position is already in closing process")

// ClosePosition closes the current position by a percentage.
// percentage 0.1 means close 10% position
// tag is the order tag you want to attach, you may pass multiple tags, the tags will be combined into one tag string by commas.
func (e *GeneralOrderExecutor) ClosePosition(ctx context.Context, percentage fixedpoint.Value, tags ...string) error {
	if !e.position.SetClosing(true) {
		return ErrPositionAlreadyClosing
	}
	defer e.position.SetClosing(false)

	submitOrder := e.position.NewMarketCloseOrder(percentage)
	if submitOrder == nil {
		return nil
	}

	// Average cost is the reference price for the min-notional check. The short
	// spot path overwrites it with the ticker price it already queries. A zero
	// price makes notional zero and would block every close, so only the
	// quantity check applies in that case.
	referencePrice := e.position.AverageCost

	if e.session.Futures { // Futures: Use base qty in e.position
		submitOrder.Quantity = e.position.GetBase().Abs()
		submitOrder.ReduceOnly = true

		if e.position.IsLong() {
			submitOrder.Side = types.SideTypeSell
		} else if e.position.IsShort() {
			submitOrder.Side = types.SideTypeBuy
		} else {
			return fmt.Errorf("unexpected position side: %+v", e.position)
		}

	} else { // Spot and spot margin
		// check base balance and adjust the close position order
		if e.position.IsLong() {
			if baseBalance, ok := e.session.Account.Balance(e.position.Market.BaseCurrency); ok {
				submitOrder.Quantity = fixedpoint.Min(submitOrder.Quantity, baseBalance.Available)
			}
			if submitOrder.Quantity.IsZero() {
				return fmt.Errorf("insufficient base balance, can not sell: %+v", submitOrder)
			}
		} else if e.position.IsShort() {
			if quoteBalance, ok := e.session.Account.Balance(e.position.Market.QuoteCurrency); ok {
				ticker, err := e.session.Exchange.QueryTicker(ctx, e.position.Symbol)
				if err != nil {
					return err
				}
				currentPrice := ticker.Sell
				referencePrice = currentPrice
				submitOrder.Quantity = AdjustQuantityByMaxAmount(submitOrder.Quantity, currentPrice, quoteBalance.Available)
				if submitOrder.Quantity.IsZero() {
					return fmt.Errorf("insufficient quote balance, can not buy: %+v", submitOrder)
				}
			}
		}
	}

	submitOrder.Quantity = e.position.Market.TruncateQuantity(submitOrder.Quantity)
	minQuantity := e.position.Market.MinQuantity
	minNotional := e.position.Market.MinNotional
	notionalTooSmall := referencePrice.Sign() > 0 && !minNotional.IsZero() &&
		submitOrder.Quantity.Mul(referencePrice).Compare(minNotional) <= 0
	if submitOrder.Quantity.Sign() <= 0 ||
		(!minQuantity.IsZero() && submitOrder.Quantity.Compare(minQuantity) <= 0) ||
		notionalTooSmall {
		log.Warnf("skip closing %s position: quantity %v, min quantity %v, min notional %v",
			e.symbol, submitOrder.Quantity, minQuantity, minNotional)
		return nil
	}

	tagStr := strings.Join(tags, ",")
	submitOrder.Tag = tagStr

	Notify("Closing %s position %s with tags: %s", e.symbol, percentage.Percentage(), tagStr)

	createdOrders, err := e.SubmitOrders(ctx, *submitOrder)
	if err != nil {
		return err
	}

	if queryOrderService, ok := e.session.Exchange.(types.ExchangeOrderQueryService); ok && !IsBackTesting {
		switch submitOrder.Type {
		case types.OrderTypeMarket:
			_, err2 := retry.QueryOrderUntilFilled(ctx, queryOrderService, createdOrders[0].AsQuery())
			if err2 != nil {
				log.WithError(err2).Errorf("unable to query order")
			}
		}
	}

	return nil
}

func (e *GeneralOrderExecutor) TradeCollector() *core.TradeCollector {
	return e.tradeCollector
}

func (e *GeneralOrderExecutor) Session() *ExchangeSession {
	return e.session
}

func (e *GeneralOrderExecutor) Position() *types.Position {
	return e.position
}

// This implements PositionReader interface
func (e *GeneralOrderExecutor) CurrentPosition() *types.Position {
	return e.position
}

// This implements PositionResetter interface
func (e *GeneralOrderExecutor) ResetPosition() error {
	e.position.Reset()
	return nil
}
