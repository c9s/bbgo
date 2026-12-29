package maxapi

import (
	"strings"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type KLine struct {
	Symbol    string                     `json:"M"`
	Interval  string                     `json:"R"`
	StartTime types.MillisecondTimestamp `json:"ST"`
	EndTime   types.MillisecondTimestamp `json:"ET"`
	Open      fixedpoint.Value           `json:"O"`
	High      fixedpoint.Value           `json:"H"`
	Low       fixedpoint.Value           `json:"L"`
	Close     fixedpoint.Value           `json:"C"`
	Volume    fixedpoint.Value           `json:"v"`
	Closed    bool                       `json:"x"`
}

func (k KLine) KLine() types.KLine {
	return types.KLine{
		Exchange:  types.ExchangeMax,
		Symbol:    strings.ToUpper(k.Symbol), // global symbol
		Interval:  types.Interval(k.Interval),
		StartTime: types.Time(k.StartTime),
		EndTime:   types.Time(k.EndTime),
		Open:      k.Open,
		Close:     k.Close,
		High:      k.High,
		Low:       k.Low,
		Volume:    k.Volume,
		// QuoteVolume:    util.MustParseFloat(k.QuoteAssetVolume),
		// LastTradeID:    0,
		// NumberOfTrades: k.TradeNum,
		Closed: k.Closed,
	}
}
