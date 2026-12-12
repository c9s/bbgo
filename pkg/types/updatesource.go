package types

// TradeUpdateSource is anything that delivers trade updates: a user data
// stream, or a component that merges several sources of trades.
type TradeUpdateSource interface {
	OnTradeUpdate(cb func(trade Trade))
}

// OrderUpdateSource is anything that delivers order updates: a user data
// stream, or a component that merges several sources of order updates.
type OrderUpdateSource interface {
	OnOrderUpdate(cb func(order Order))
}

var _ TradeUpdateSource = Stream(nil)
var _ OrderUpdateSource = Stream(nil)
