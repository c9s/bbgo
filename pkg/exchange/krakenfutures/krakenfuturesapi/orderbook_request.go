package krakenfuturesapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command GetRequest requestgen -method GET

// OrderBook is the full order book of /orderbook: asks ascending, bids descending.
type OrderBook struct {
	Asks []PriceLevel `json:"asks"`
	Bids []PriceLevel `json:"bids"`
}

type OrderBookResponse struct {
	APIResponse
	OrderBook OrderBook `json:"orderBook"`
}

//go:generate GetRequest -url "/derivatives/api/v3/orderbook" -type GetOrderBookRequest -responseType .OrderBookResponse -rateLimiter 1+1/1s
type GetOrderBookRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,query,required"`
}

func (c *RestClient) NewGetOrderBookRequest(symbol string) *GetOrderBookRequest {
	return &GetOrderBookRequest{client: c, symbol: symbol}
}
