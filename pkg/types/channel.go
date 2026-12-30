package types

type Channel string

const (
	BookChannel   = Channel("book")
	KLineChannel  = Channel("kline")
	TickerChannel = Channel("ticker")

	BookTickerChannel  = Channel("bookTicker")
	MarketTradeChannel = Channel("trade")
	AggTradeChannel    = Channel("aggTrade")
	ForceOrderChannel  = Channel("forceOrder")

	// channels for futures
	MarkPriceChannel       = Channel("markPrice")
	IndexPriceKLineChannel = Channel("indexPriceKline")

	// PremiumIndexKLineChannel carries the premium index of a perpetual
	// contract as klines. Its values are a basis, not prices.
	PremiumIndexKLineChannel = Channel("premiumIndexKline")

	LiquidationOrderChannel = Channel("liquidationOrder")

	// ContractInfoChannel is the contract info provided by the exchange
	ContractInfoChannel = Channel("contractInfo")
)
