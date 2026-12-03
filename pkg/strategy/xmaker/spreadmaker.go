package xmaker

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/exchange/retry"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type SpreadMaker struct {
	Enabled bool `json:"enabled"`

	MinProfitRatio   fixedpoint.Value `json:"minProfitRatio"`
	MaxQuoteAmount   fixedpoint.Value `json:"maxQuoteAmount"`
	MaxOrderLifespan types.Duration   `json:"maxOrderLifespan"`

	SignalThreshold float64 `json:"signalThreshold"`

	ReverseSignalOrderCancel bool `json:"reverseSignalOrderCancel"`

	MakerOnly bool `json:"makerOnly"`

	// order is the current spread maker order on the maker makerExchange
	order *types.Order

	// orderStore stores the history maker orders
	orderStore *core.OrderStore

	orderTimingTracker *types.OrderTimingTracker

	session *bbgo.ExchangeSession

	market types.Market

	orderQueryService types.ExchangeOrderQueryService

	symbol string

	// dryRun, when true, skips real order submission/cancellation and only logs the intent.
	dryRun bool

	mu sync.Mutex
}

func (c *SpreadMaker) Defaults() error {
	if c.MinProfitRatio.IsZero() {
		c.MinProfitRatio = fixedpoint.NewFromFloat(0.01 * 0.01)
	}

	if c.MaxQuoteAmount.IsZero() {
		c.MaxQuoteAmount = fixedpoint.NewFromFloat(100)
	}

	if c.MaxOrderLifespan == 0 {
		c.MaxOrderLifespan = types.Duration(2 * time.Second)
	}

	return nil
}

func (c *SpreadMaker) updateOrder(ctx context.Context) (*types.Order, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	retOrder, err := c.orderQueryService.QueryOrder(ctx, c.order.AsQuery())
	if err != nil {
		return nil, err
	}

	c.order = retOrder
	return retOrder, nil
}

// canSpreadMaking checks if the current position and signal can place a spread-making order
// if true, then it returns the order to be placed
func (c *SpreadMaker) canSpreadMaking(
	signal float64, position *types.Position,
	uncoveredPosition, hedgeDelta fixedpoint.Value,
	makerMarket types.Market,
	bestBidPrice, bestAskPrice fixedpoint.Value,
) (*types.SubmitOrder, bool) {
	side := position.Side()

	if !isSignalSidePosition(signal, side) {
		return nil, false
	}

	if uncoveredPosition.IsZero() {
		return nil, false
	}

	if math.Abs(signal) < c.SignalThreshold {
		return nil, false
	}

	base := uncoveredPosition.Neg()
	cost := position.GetAverageCost()
	profitPrice := getPositionProfitPrice(side, cost, c.session.MakerFeeRate.Add(c.MinProfitRatio))

	maxQuantity := c.MaxQuoteAmount.Div(cost)
	orderQuantity := base.Abs()
	orderQuantity = fixedpoint.Min(orderQuantity, maxQuantity)
	orderSide := side.Reverse()

	switch orderSide {
	case types.SideTypeSell:
		targetPrice := bestBidPrice.Add(makerMarket.TickSize)
		targetPrice = fixedpoint.Max(profitPrice, targetPrice)
		if c.market.IsDustQuantity(orderQuantity, targetPrice) {
			return nil, false
		}

		return c.newMakerOrder(makerMarket, orderSide, targetPrice, orderQuantity), true

	case types.SideTypeBuy:
		targetPrice := bestAskPrice.Sub(makerMarket.TickSize)
		targetPrice = fixedpoint.Min(profitPrice, targetPrice)
		if c.market.IsDustQuantity(orderQuantity, targetPrice) {
			return nil, false
		}

		return c.newMakerOrder(makerMarket, orderSide, targetPrice, orderQuantity), true
	}

	return nil, false
}

func (c *SpreadMaker) newMakerOrder(
	market types.Market,
	side types.SideType,
	targetPrice, orderQuantity fixedpoint.Value,
) *types.SubmitOrder {
	orderType := types.OrderTypeLimit
	if c.MakerOnly {
		orderType = types.OrderTypeLimitMaker
	}

	return &types.SubmitOrder{
		Symbol:      c.symbol,
		Side:        side,
		Type:        orderType,
		Price:       targetPrice,
		Quantity:    orderQuantity,
		Market:      market,
		TimeInForce: types.TimeInForceGTC,
	}
}

func (c *SpreadMaker) getOrder() (o types.Order, ok bool) {
	c.mu.Lock()
	if c.order != nil {
		o = *c.order
		ok = true
	}
	c.mu.Unlock()
	return o, ok
}

func (c *SpreadMaker) cancelOrder(ctx context.Context) error {
	if c.dryRun {
		log.Infof("[dryRun] skip canceling spread maker order")
		return nil
	}

	if order, ok := c.getOrder(); ok {
		recordSendCancelOrders(c.orderTimingTracker, time.Now(), order)
		return retry.CancelOrdersUntilSuccessful(ctx, c.session.Exchange, order)
	}

	return nil
}

// cancelAndQueryOrder cancels the current order and queries the order status until the order is canceled
func (c *SpreadMaker) cancelAndQueryOrder(ctx context.Context) (*types.Order, error) {
	if err := c.cancelOrder(ctx); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.order == nil {
		return nil, nil
	}

	finalOrder, err := retry.QueryOrderUntilCanceled(ctx, c.orderQueryService, c.order.AsQuery())
	if err != nil {
		return nil, err
	}

	recordOrderTimingUpdate(c.orderTimingTracker, *finalOrder)

	c.order = nil
	return finalOrder, nil
}

func (c *SpreadMaker) shouldKeepOrder(o types.Order, now time.Time) bool {
	creationTime := o.CreationTime.Time()
	if creationTime.IsZero() {
		return false
	}

	if creationTime.Add(c.MaxOrderLifespan.Duration()).Before(now) {
		return true
	}

	return false
}

func (c *SpreadMaker) placeOrder(ctx context.Context, submitOrder *types.SubmitOrder) (*types.Order, error) {
	if c.dryRun {
		log.Infof("[dryRun] spread maker order: %+v", submitOrder)
		return nil, nil
	}

	sendAt := time.Now()
	createdOrder, err := c.session.Exchange.SubmitOrder(ctx, *submitOrder)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	c.order = createdOrder
	c.mu.Unlock()

	if createdOrder != nil {
		c.orderStore.Add(*createdOrder)
		c.orderTimingTracker.RecordOrder(*createdOrder, sendAt)
	}

	return createdOrder, nil
}

func (c *SpreadMaker) Bind(ctx context.Context, session *bbgo.ExchangeSession, symbol, strategyID string) error {
	c.symbol = symbol
	c.orderStore = core.NewOrderStore(symbol)
	c.session = session
	c.market, _ = c.session.Market(symbol)
	c.orderQueryService = c.session.Exchange.(types.ExchangeOrderQueryService)

	c.orderTimingTracker = types.NewOrderTimingTracker(
		types.OttWithSymbol(symbol),
		types.OttWithStrategy(ID, strategyID),
	)
	c.orderTimingTracker.StartPruning(ctx, 0)
	return nil
}
