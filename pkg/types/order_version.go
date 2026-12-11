package types

// closedStatusRank is the rank of every closed status.
const closedStatusRank = 4

// statusRank orders the lifecycle of an order. A closed order has the highest
// rank, whichever way it closed. An unknown status ranks below everything.
func (o OrderStatus) statusRank() int {
	switch o {
	case OrderStatusTriggering:
		return 0
	case OrderStatusTriggered:
		return 1
	case OrderStatusNew:
		return 2
	case OrderStatusPartiallyFilled:
		return 3
	}

	if o.Closed() {
		return closedStatusRank
	}

	return -1
}

// IsNewerThan reports whether o is a strictly newer state of the same order
// than prev, so that a consumer de-duplicating updates from several sources
// emits each state change once.
//
// It compares the status rank (Triggering < Triggered < New < PartiallyFilled <
// closed) and then the executed quantity. It never consults UpdateTime, whose
// precision differs between the stream and REST on some exchanges, so an
// identical state read twice is never newer. A closed order replaces another
// closed state only when its executed quantity grows, which covers a stream
// CANCELED racing a REST FILLED.
//
// This differs from the order book's isNewerOrderUpdate, which may report a
// duplicate as newer because its handling is idempotent.
func (o Order) IsNewerThan(prev Order) bool {
	rank, prevRank := o.Status.statusRank(), prev.Status.statusRank()
	if rank != prevRank {
		return rank > prevRank && prevRank < closedStatusRank
	}

	return o.ExecutedQuantity.Compare(prev.ExecutedQuantity) > 0
}
