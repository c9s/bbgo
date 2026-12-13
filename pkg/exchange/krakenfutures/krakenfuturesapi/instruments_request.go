package krakenfuturesapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET

// Instrument is an entry of /instruments.
//
// Kraken lists two kinds of contracts today, both "flexible_futures" (multi-collateral, linear,
// margined and settled in USD): PF_ perpetuals (PF_XBTUSD) and FF_ fixed maturity futures
// (FF_ETHUSD_261225, with LastTradingTime). The PI_ / FI_ inverse contracts are gone.
type Instrument struct {
	Symbol   string `json:"symbol"`
	Type     string `json:"type"`
	Base     string `json:"base"`
	Quote    string `json:"quote"`
	Pair     string `json:"pair"`
	Category string `json:"category"`

	TickSize     fixedpoint.Value `json:"tickSize"`
	ContractSize fixedpoint.Value `json:"contractSize"`

	// ContractValueTradePrecision is the number of decimals of an order size, and can be
	// negative (e.g. -1: sizes are multiples of 10).
	ContractValueTradePrecision int `json:"contractValueTradePrecision"`

	ImpactMidSize   fixedpoint.Value `json:"impactMidSize"`
	MaxPositionSize fixedpoint.Value `json:"maxPositionSize"`

	Tradeable bool `json:"tradeable"`
	Suspended bool `json:"suspended"`
	PostOnly  bool `json:"postOnly"`

	OpeningDate     *time.Time `json:"openingDate"`
	LastTradingTime *time.Time `json:"lastTradingTime"`

	FundingRateCoefficient fixedpoint.Value `json:"fundingRateCoefficient"`
	MaxRelativeFundingRate fixedpoint.Value `json:"maxRelativeFundingRate"`

	MarginLevels []MarginLevel `json:"marginLevels"`
}

// MarginLevel is a step of the margin schedule: the margins apply from NumNonContractUnits
// (the position value in the quote currency) upwards.
type MarginLevel struct {
	NumNonContractUnits fixedpoint.Value `json:"numNonContractUnits"`
	InitialMargin       fixedpoint.Value `json:"initialMargin"`
	MaintenanceMargin   fixedpoint.Value `json:"maintenanceMargin"`
}

type InstrumentsResponse struct {
	APIResponse
	Instruments []Instrument `json:"instruments"`
}

//go:generate GetRequest -url "/derivatives/api/v3/instruments" -type GetInstrumentsRequest -responseType .InstrumentsResponse -rateLimiter 1+1/1s
type GetInstrumentsRequest struct {
	client requestgen.APIClient
}

func (c *RestClient) NewGetInstrumentsRequest() *GetInstrumentsRequest {
	return &GetInstrumentsRequest{client: c}
}
