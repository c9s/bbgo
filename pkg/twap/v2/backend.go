package twap

import (
	"context"
	"time"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/types"
)

// gracefulCancelTimeout bounds the cancel of the remaining active orders when the
// execution finishes.
const gracefulCancelTimeout = 30 * time.Second

// backend is the order plumbing the TWAP loop drives: submitting, cancelling, and the
// stores that tell the loop what is open and how much has filled.
//
// There are two implementations. The standalone executor owns an exchangeBackend built
// on a types.Exchange and its own streams. The session executor borrows the caller's
// *bbgo.GeneralOrderExecutor, so the fills land on the caller's position — which the
// caller can persist and restore — and every executor shares the one pair of stream
// connections the session already holds.
type backend interface {
	SubmitOrders(ctx context.Context, submitOrders ...types.SubmitOrder) (types.OrderSlice, error)

	// GracefulCancel cancels the given orders, or every active order when none are
	// given, and waits for the cancels to be confirmed.
	GracefulCancel(ctx context.Context, orders ...types.Order) error

	ActiveMakerOrders() *bbgo.ActiveOrderBook
	OrderStore() *core.OrderStore
	TradeCollector() *core.TradeCollector
	Position() *types.Position
}

// *bbgo.GeneralOrderExecutor is the session-mode backend.
var _ backend = (*bbgo.GeneralOrderExecutor)(nil)

// exchangeBackend submits straight to an exchange, with stores of its own. It is what
// the standalone executor used to do inline.
type exchangeBackend struct {
	exchange types.Exchange

	activeMakerOrders *bbgo.ActiveOrderBook
	orderStore        *core.OrderStore
	position          *types.Position
	tradeCollector    *core.TradeCollector
}

func newExchangeBackend(exchange types.Exchange, symbol string, market types.Market) *exchangeBackend {
	orderStore := core.NewOrderStore(symbol)
	position := types.NewPositionFromMarket(market)

	return &exchangeBackend{
		exchange:          exchange,
		activeMakerOrders: bbgo.NewActiveOrderBook(symbol),
		orderStore:        orderStore,
		position:          position,
		tradeCollector:    core.NewTradeCollector(symbol, position, orderStore),
	}
}

func (b *exchangeBackend) SubmitOrders(
	ctx context.Context, submitOrders ...types.SubmitOrder,
) (types.OrderSlice, error) {
	var createdOrders types.OrderSlice
	for _, submitOrder := range submitOrders {
		createdOrder, err := b.exchange.SubmitOrder(ctx, submitOrder)
		if err != nil {
			return createdOrders, err
		}

		if createdOrder == nil {
			continue
		}

		b.orderStore.Add(*createdOrder)
		b.activeMakerOrders.Add(*createdOrder)
		createdOrders = append(createdOrders, *createdOrder)
	}

	b.tradeCollector.Process()
	return createdOrders, nil
}

func (b *exchangeBackend) GracefulCancel(ctx context.Context, orders ...types.Order) error {
	return b.activeMakerOrders.GracefulCancel(ctx, b.exchange, orders...)
}

func (b *exchangeBackend) ActiveMakerOrders() *bbgo.ActiveOrderBook { return b.activeMakerOrders }
func (b *exchangeBackend) OrderStore() *core.OrderStore             { return b.orderStore }
func (b *exchangeBackend) TradeCollector() *core.TradeCollector     { return b.tradeCollector }
func (b *exchangeBackend) Position() *types.Position                { return b.position }

// bindStream wires the stores to the stream that carries the order and trade updates.
func (b *exchangeBackend) bindStream(userDataStream types.Stream) {
	b.orderStore.BindStream(userDataStream)
	b.activeMakerOrders.BindStream(userDataStream)
	b.tradeCollector.BindStream(userDataStream)
}
