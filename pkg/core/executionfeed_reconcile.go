package core

import (
	"context"
	"strconv"
	"time"

	"github.com/c9s/bbgo/pkg/types"
)

// EnableOrderReconciliation lets the feed query orders. orderQuery may be nil;
// the feed then emits the open orders the stream missed, but cannot read the
// final state of an order that closed without an update, nor its trades.
func (f *ExecutionFeed) EnableOrderReconciliation(
	openOrderQuery OpenOrderQueryService, orderQuery types.ExchangeOrderQueryService,
) {
	f.openOrderQuery = openOrderQuery
	f.orderQuery = orderQuery
}

type reconcileWork struct {
	// vanished are the open orders that left the exchange's open orders
	// without a closing update
	vanished []types.Order

	// unknown are the orders known only from their trades
	unknown []types.OrderQuery

	// unmatched are the orders whose executed quantity exceeds their trades
	unmatched []types.Order
}

// Reconcile compares the open orders of every active symbol with what the
// feed knows, and queries what is missing.
func (f *ExecutionFeed) Reconcile(ctx context.Context) {
	if f.openOrderQuery == nil {
		return
	}

	for _, symbol := range f.ActiveSymbols() {
		if ctx.Err() != nil {
			return
		}

		f.reconcileSymbol(ctx, symbol)
	}
}

func (f *ExecutionFeed) reconcileSymbol(ctx context.Context, symbol string) {
	queryTime := f.now()
	openOrders, err := f.openOrderQuery.QueryOpenOrders(ctx, symbol)
	if err != nil {
		metricsExecutionFeedQueryErrors.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
		f.logger.WithError(err).Warnf("unable to query %s open orders", symbol)
		return
	}

	open := make(map[uint64]struct{}, len(openOrders))
	for _, order := range openOrders {
		open[order.OrderID] = struct{}{}
		f.HandleOrder(order, orderSourceReconcile)
	}

	if f.orderQuery == nil {
		return
	}

	work := f.collectReconcileWork(symbol, open, queryTime, false)

	for _, order := range work.vanished {
		f.queryOrder(ctx, order.AsQuery())
	}

	for _, q := range work.unknown {
		f.queryOrder(ctx, q)
	}

	// read again: the queries above may have moved the executed quantities
	work = f.collectReconcileWork(symbol, open, queryTime, true)
	for _, order := range work.unmatched {
		trades, err := f.orderQuery.QueryOrderTrades(ctx, order.AsQuery())
		if err != nil {
			metricsExecutionFeedQueryErrors.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
			f.logger.WithError(err).Warnf("unable to query the trades of order #%d", order.OrderID)
			continue
		}

		for _, trade := range trades {
			f.HandleTrade(trade, types.TradeSourceReconcile)
		}
	}
}

func (f *ExecutionFeed) queryOrder(ctx context.Context, q types.OrderQuery) {
	order, err := f.orderQuery.QueryOrder(ctx, q)
	if err != nil {
		metricsExecutionFeedQueryErrors.WithLabelValues(f.sessionName, f.exchange.String()).Inc()
		f.logger.WithError(err).Warnf("unable to query order #%s", q.OrderID)
		return
	}

	if order != nil {
		f.HandleOrder(*order, orderSourceReconcile)
	}
}

// collectReconcileWork reads the tracked orders of a symbol. An order updated
// after the open orders were queried is not taken for vanished, because the
// query may not have seen it. The trades of an order are checked only once
// they have settled (trackedOrder.settledAt). With unmatched, the orders whose
// trades are to be queried are collected and marked as checked.
func (f *ExecutionFeed) collectReconcileWork(
	symbol string, open map[uint64]struct{}, queryTime time.Time, unmatched bool,
) (work reconcileWork) {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := f.now()
	for k, o := range f.orders {
		if k.symbol != symbol || o.excluded {
			continue
		}

		if !o.known {
			if !o.settledAt.After(now) {
				work.unknown = append(work.unknown, types.OrderQuery{
					Symbol:  symbol,
					OrderID: strconv.FormatUint(k.id, 10),
				})
			}
			continue
		}

		if _, ok := open[k.id]; !ok && !o.order.Status.Closed() && o.updatedAt.Before(queryTime) {
			work.vanished = append(work.vanished, o.order)
			continue
		}

		if !unmatched {
			continue
		}

		executed := o.order.ExecutedQuantity
		if executed.Compare(o.tradeQuantity) > 0 &&
			executed.Compare(o.checkedQuantity) > 0 &&
			!o.settledAt.After(now) {
			// query the trades once per executed quantity
			o.checkedQuantity = executed
			work.unmatched = append(work.unmatched, o.order)
		}
	}

	return work
}
