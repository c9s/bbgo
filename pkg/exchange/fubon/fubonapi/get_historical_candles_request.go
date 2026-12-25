package fubonapi

import (
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/requestgen"
)

// Session is a trading session. A candle query covers one session only.
type Session string

const (
	SessionRegular    Session = "REGULAR"
	SessionAfterHours Session = "AFTERHOURS"
)

// Timeframe is a candle interval in minutes. Regular-session 30 and 60 minute candles start at
// 08:45, not on the clock hour.
type Timeframe string

const (
	Timeframe1  Timeframe = "1"
	Timeframe5  Timeframe = "5"
	Timeframe15 Timeframe = "15"
	Timeframe30 Timeframe = "30"
	Timeframe60 Timeframe = "60"
)

// Candle is a candle; Date is its start. ContractMonth is the contract it was traded in, which
// changes at the rollover of the continuous series.
type Candle struct {
	Date          time.Time        `json:"date"`
	ContractMonth string           `json:"contractMonth"`
	Open          fixedpoint.Value `json:"open"`
	High          fixedpoint.Value `json:"high"`
	Low           fixedpoint.Value `json:"low"`
	Close         fixedpoint.Value `json:"close"`
	Volume        fixedpoint.Value `json:"volume"`
}

// HistoricalCandlesResponse is the answer of historical/candles.
type HistoricalCandlesResponse struct {
	Product       string    `json:"product"`
	ContractMonth string    `json:"contractMonth"`
	Exchange      string    `json:"exchange"`
	Session       Session   `json:"session"`
	Timeframe     Timeframe `json:"timeframe"`
	Sort          string    `json:"sort"`
	Data          []Candle  `json:"data"`
}

// GetHistoricalCandlesRequest queries the candles of a 3-letter product, by default of the
// continuous near month. from and to are TRADING dates (yyyy-mm-dd): a night candle belongs to the
// next trading date. The range must be under one year; no data is HTTP 404.
//
//go:generate requestgen -method GET -url historical/candles/:product -type GetHistoricalCandlesRequest -responseType .HistoricalCandlesResponse
type GetHistoricalCandlesRequest struct {
	client        requestgen.AuthenticatedAPIClient
	product       string    `param:"product,slug,required"`
	timeframe     Timeframe `param:"timeframe,query,required"`
	from          *string   `param:"from,query"`
	to            *string   `param:"to,query"`
	session       *Session  `param:"session,query"`
	sort          *string   `param:"sort,query"`
	contractMonth *string   `param:"contractMonth,query"`
}

// NewGetHistoricalCandlesRequest takes the product here: the generated Do does not reject a missing
// one.
func (c *RestClient) NewGetHistoricalCandlesRequest(product string) *GetHistoricalCandlesRequest {
	return &GetHistoricalCandlesRequest{client: c, product: product}
}
