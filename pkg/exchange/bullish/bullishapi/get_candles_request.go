package bullishapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// Candle is an OHLCV candle. CreatedAtTimestamp is its open time; Volume is in the base asset.
type Candle struct {
	Open               fixedpoint.Value           `json:"open"`
	High               fixedpoint.Value           `json:"high"`
	Low                fixedpoint.Value           `json:"low"`
	Close              fixedpoint.Value           `json:"close"`
	Volume             fixedpoint.Value           `json:"volume"`
	OtcVolume          fixedpoint.Value           `json:"otcVolume"`
	CreatedAtTimestamp types.MillisecondTimestamp `json:"createdAtTimestamp"`
}

type CandlePage struct {
	Data  []Candle `json:"data"`
	Links Links    `json:"links"`
}

// GetCandlesRequest returns the candles of a market, newest first, at most 100 per page.
//
// Both bounds are required, and both are exclusive despite their names: use TimeRange, which
// widens them so that candles opening exactly on a bound are included.
//
//go:generate requestgen -method GET -url "/trading-api/v1/markets/:symbol/candle" -type GetCandlesRequest -responseType .CandlePage
type GetCandlesRequest struct {
	client requestgen.APIClient

	symbol     string     `param:"symbol,slug,required"`
	timeBucket TimeBucket `param:"timeBucket,query,required"`
	since      string     `param:"createdAtDatetime[gte],query,required"`
	until      string     `param:"createdAtDatetime[lte],query,required"`

	pageSize *PageSize `param:"_pageSize,query"`
	nextPage *string   `param:"_nextPage,query"`

	// metaData is always true: without it the response is a bare array, with no cursor to
	// the next page
	metaData bool `param:"_metaData,query"`
}

func (c *RestClient) NewGetCandlesRequest(symbol string, timeBucket TimeBucket) *GetCandlesRequest {
	return &GetCandlesRequest{client: c, symbol: symbol, timeBucket: timeBucket, metaData: true}
}

// TimeRange selects the candles that open within [start, end].
func (r *GetCandlesRequest) TimeRange(start, end time.Time) *GetCandlesRequest {
	r.since = FormatDatetime(start.Add(-time.Millisecond))
	r.until = FormatDatetime(end.Add(time.Millisecond))
	return r
}
