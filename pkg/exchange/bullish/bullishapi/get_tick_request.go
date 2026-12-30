package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// Tick is the 24 hour ticker of a market, from REST and from the tick WebSocket.
type Tick struct {
	Symbol string `json:"symbol"`

	BestBid   fixedpoint.Value `json:"bestBid"`
	BidVolume fixedpoint.Value `json:"bidVolume"`
	BestAsk   fixedpoint.Value `json:"bestAsk"`
	AskVolume fixedpoint.Value `json:"askVolume"`

	Open        fixedpoint.Value `json:"open"`
	High        fixedpoint.Value `json:"high"`
	Low         fixedpoint.Value `json:"low"`
	Close       fixedpoint.Value `json:"close"`
	Last        fixedpoint.Value `json:"last"`
	Change      fixedpoint.Value `json:"change"`
	Percentage  fixedpoint.Value `json:"percentage"`
	Average     fixedpoint.Value `json:"average"`
	VWAP        fixedpoint.Value `json:"vwap"`
	BaseVolume  fixedpoint.Value `json:"baseVolume"`
	QuoteVolume fixedpoint.Value `json:"quoteVolume"`

	// derivatives
	MarkPrice    fixedpoint.Value `json:"markPrice"`
	FundingRate  fixedpoint.Value `json:"fundingRate"`
	OpenInterest fixedpoint.Value `json:"openInterest"`

	CreatedAtTimestamp   types.MillisecondTimestamp `json:"createdAtTimestamp"`
	PublishedAtTimestamp types.MillisecondTimestamp `json:"publishedAtTimestamp"`
}

//go:generate requestgen -method GET -url "/trading-api/v1/markets/:symbol/tick" -type GetTickRequest -responseType .Tick
type GetTickRequest struct {
	client requestgen.APIClient

	symbol string `param:"symbol,slug,required"`
}

func (c *RestClient) NewGetTickRequest(symbol string) *GetTickRequest {
	return &GetTickRequest{client: c, symbol: symbol}
}
