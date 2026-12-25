package fubon

import (
	"time"

	"github.com/c9s/bbgo/pkg/exchange/fubon/fubonapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func toMarket(root string, multiplier fixedpoint.Value) types.Market {
	one := fixedpoint.NewFromInt(1)
	return types.Market{
		Exchange: types.ExchangeFubon, Symbol: root + "TWD", LocalSymbol: root,
		BaseCurrency: root, QuoteCurrency: "TWD", StepSize: one, TickSize: one,
		MinQuantity: multiplier, ContractValue: multiplier, MinNotional: one, MinAmount: one,
	}
}

func toKLine(symbol string, interval types.Interval, candle fubonapi.Candle, multiplier fixedpoint.Value, now time.Time) types.KLine {
	end := candle.Date.Add(interval.Duration() - time.Millisecond)
	return types.KLine{
		Exchange: types.ExchangeFubon, Symbol: symbol, Interval: interval,
		StartTime: types.Time(candle.Date), EndTime: types.Time(end),
		Open: candle.Open, High: candle.High, Low: candle.Low, Close: candle.Close,
		Volume: candle.Volume.Mul(multiplier), Closed: !end.After(now),
	}
}

func toTicker(quote *fubonapi.Quote, multiplier fixedpoint.Value) *types.Ticker {
	return &types.Ticker{
		Time: quote.LastTrade.Time.Time(), Last: quote.LastTrade.Price,
		Open: quote.OpenPrice, High: quote.HighPrice, Low: quote.LowPrice,
		Volume: quote.Total.TradeVolume.Mul(multiplier),
		Buy:    quote.LastTrade.Bid, Sell: quote.LastTrade.Ask,
	}
}
