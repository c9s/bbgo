package xmaker

import (
	"time"

	"github.com/c9s/bbgo/pkg/types"
)

// recordOrderTimingUpdate feeds an order snapshot into tracker, routing it by status: New
// records the server ack time, PartiallyFilled/Filled both record a fill (the tracker tells
// a full fill from a partial one via order.Status), and Canceled records the terminal cancel
// snapshot so CancelWorked()/AdditionalFilledVolume() can be evaluated from it. Other
// terminal statuses (rejected, expired, ...) carry no cancel/fill timestamp semantics here,
// so they're left unrecorded.
func recordOrderTimingUpdate(tracker *types.OrderTimingTracker, order types.Order) {
	switch order.Status {
	case types.OrderStatusNew:
		tracker.RecordServerCreated(order.OrderID, order.CreationTime.Time())
	case types.OrderStatusPartiallyFilled, types.OrderStatusFilled:
		tracker.RecordServerFilledOrder(order, order.UpdateTime.Time())
	case types.OrderStatusCanceled:
		tracker.RecordServerCancelledOrder(order, order.UpdateTime.Time())
	default:
		// do nothing, maybe add a log here?
	}
}

// recordSendCancelOrders records the "cancel sent" timestamp for every order about to be
// cancelled, right before the cancel request is issued.
func recordSendCancelOrders(tracker *types.OrderTimingTracker, sendAt time.Time, orders ...types.Order) {
	for _, o := range orders {
		tracker.RecordSendCancelOrder(o, sendAt)
	}
}
