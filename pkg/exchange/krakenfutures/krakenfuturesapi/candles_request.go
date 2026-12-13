package krakenfuturesapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET

// Candle is a candle of the charts api. Time is the start of the candle; the prices and the
// volume are decimal strings.
type Candle struct {
	Time   MillisecondTime  `json:"time"`
	Open   fixedpoint.Value `json:"open"`
	High   fixedpoint.Value `json:"high"`
	Low    fixedpoint.Value `json:"low"`
	Close  fixedpoint.Value `json:"close"`
	Volume fixedpoint.Value `json:"volume"`
}

type CandlesResponse struct {
	Candles     []Candle `json:"candles"`
	MoreCandles bool     `json:"more_candles"`
}

// GetCandlesRequest queries /api/charts/v1/{tick_type}/{symbol}/{resolution}. from and to are
// unix seconds; count caps the number of candles.
//
//go:generate GetRequest -url "/api/charts/v1/:tickType/:symbol/:resolution" -type GetCandlesRequest -responseType .CandlesResponse -rateLimiter 1+1/1s
type GetCandlesRequest struct {
	client requestgen.APIClient

	tickType   TickType   `param:"tickType,slug,required"`
	symbol     string     `param:"symbol,slug,required"`
	resolution Resolution `param:"resolution,slug,required"`

	from  *int64 `param:"from,query"`
	to    *int64 `param:"to,query"`
	count *int   `param:"count,query"`
}

func (c *RestClient) NewGetCandlesRequest(tickType TickType, symbol string, resolution Resolution) *GetCandlesRequest {
	return &GetCandlesRequest{client: c, tickType: tickType, symbol: symbol, resolution: resolution}
}
