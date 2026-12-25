package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type PriceLevel struct {
	Price              fixedpoint.Value `json:"price"`
	PriceLevelQuantity fixedpoint.Value `json:"priceLevelQuantity"`
}

// OrderBook is the hybrid order book: the order book merged with the AMM liquidity.
type OrderBook struct {
	Symbol         string                     `json:"symbol"`
	Bids           []PriceLevel               `json:"bids"`
	Asks           []PriceLevel               `json:"asks"`
	SequenceNumber int64                      `json:"sequenceNumber"`
	Datetime       string                     `json:"datetime"`
	Timestamp      types.MillisecondTimestamp `json:"timestamp"`
}

//go:generate requestgen -method GET -url "/trading-api/v1/markets/:symbol/orderbook/hybrid" -type GetOrderBookRequest -responseType .OrderBook
type GetOrderBookRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"`
}

func (c *RestClient) NewGetOrderBookRequest(symbol string) *GetOrderBookRequest {
	return &GetOrderBookRequest{client: c, symbol: symbol}
}
