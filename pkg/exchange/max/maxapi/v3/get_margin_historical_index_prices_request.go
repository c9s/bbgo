package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type HistoricalIndexPrice struct {
	Timestamp types.MillisecondTimestamp `json:"timestamp"`
	Price     fixedpoint.Value           `json:"price"`
}

//go:generate GetRequest -url "/api/v3/wallet/m/historical_index_prices" -type GetMarginHistoricalIndexPricesRequest -responseType []HistoricalIndexPrice
type GetMarginHistoricalIndexPricesRequest struct {
	client requestgen.APIClient

	market    string    `param:"market,required"`
	startTime time.Time `param:"start_time,milliseconds,required"`
	endTime   time.Time `param:"end_time,milliseconds,required"`
}

func (c *Client) NewGetMarginHistoricalIndexPricesRequest(market string, startTime, endTime time.Time) *GetMarginHistoricalIndexPricesRequest {
	return &GetMarginHistoricalIndexPricesRequest{client: c, market: market, startTime: startTime, endTime: endTime}
}
