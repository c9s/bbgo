package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// MarketTrade is an anonymous public trade, from REST and from the anonymousTrades WebSocket.
type MarketTrade struct {
	Symbol             string                     `json:"symbol"`
	TradeID            string                     `json:"tradeId"`
	Price              fixedpoint.Value           `json:"price"`
	Quantity           fixedpoint.Value           `json:"quantity"`
	Side               Side                       `json:"side"`
	IsTaker            bool                       `json:"isTaker"`
	CreatedAtTimestamp types.MillisecondTimestamp `json:"createdAtTimestamp"`
}

// GetMarketTradesRequest returns the latest 100 trades of a market, newest first. It has no
// paging.
//
//go:generate requestgen -method GET -url "/trading-api/v1/markets/:symbol/trades" -type GetMarketTradesRequest -responseType []MarketTrade
type GetMarketTradesRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"`
}

func (c *RestClient) NewGetMarketTradesRequest(symbol string) *GetMarketTradesRequest {
	return &GetMarketTradesRequest{client: c, symbol: symbol}
}
