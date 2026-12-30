package bullishapi

import (
	"time"

	"github.com/c9s/requestgen"
)

// GetTradesRequest returns the trades of the last 24 hours.
//
//go:generate requestgen -method GET -url "/trading-api/v1/trades" -type GetTradesRequest -responseType .TradePage
type GetTradesRequest struct {
	client requestgen.AuthenticatedAPIClient

	tradingAccountID string  `param:"tradingAccountId,query,required"`
	symbol           *string `param:"symbol,query"`
	orderID          *string `param:"orderId,query"`
	clientOrderID    *string `param:"clientOrderId,query"`

	pageSize *PageSize `param:"_pageSize,query"`
	nextPage *string   `param:"_nextPage,query"`
	metaData bool      `param:"_metaData,query"`
}

func (c *RestClient) NewGetTradesRequest(tradingAccountID string) *GetTradesRequest {
	return &GetTradesRequest{client: c, tradingAccountID: tradingAccountID, metaData: true}
}

// GetTradeHistoryRequest returns the trades within a window of at most 7 days, over the last
// 90 days.
//
//go:generate requestgen -method GET -url "/trading-api/v1/history/trades" -type GetTradeHistoryRequest -responseType .TradePage
type GetTradeHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	tradingAccountID string  `param:"tradingAccountId,query,required"`
	symbol           *string `param:"symbol,query"`
	orderID          *string `param:"orderId,query"`
	clientOrderID    *string `param:"clientOrderId,query"`
	since            *string `param:"createdAtDatetime[gte],query"`
	until            *string `param:"createdAtDatetime[lte],query"`

	pageSize *PageSize `param:"_pageSize,query"`
	nextPage *string   `param:"_nextPage,query"`
	metaData bool      `param:"_metaData,query"`
}

func (c *RestClient) NewGetTradeHistoryRequest(tradingAccountID string) *GetTradeHistoryRequest {
	return &GetTradeHistoryRequest{client: c, tradingAccountID: tradingAccountID, metaData: true}
}

// TimeRange selects the trades within [start, end].
func (r *GetTradeHistoryRequest) TimeRange(start, end time.Time) *GetTradeHistoryRequest {
	since, until := FormatDatetime(start), FormatDatetime(end)
	r.since, r.until = &since, &until
	return r
}
