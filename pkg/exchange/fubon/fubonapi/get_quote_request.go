package fubonapi

import (
	"encoding/json"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/requestgen"
)

// MicrosecondTime is a unix time in microseconds, the time format of the intraday api.
type MicrosecondTime time.Time

// UnmarshalJSON parses the number; null leaves the zero time.
func (t *MicrosecondTime) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*t = MicrosecondTime{}
		return nil
	}
	var micros int64
	if err := json.Unmarshal(data, &micros); err != nil {
		return err
	}
	*t = MicrosecondTime(time.UnixMicro(micros))
	return nil
}

// Time returns the time.Time value.
func (t MicrosecondTime) Time() time.Time { return time.Time(t) }

// LastTrade is the last trade of a quote, with the best bid and ask at that time.
type LastTrade struct {
	Bid   fixedpoint.Value `json:"bid"`
	Ask   fixedpoint.Value `json:"ask"`
	Price fixedpoint.Value `json:"price"`
	Size  fixedpoint.Value `json:"size"`
	Time  MicrosecondTime  `json:"time"`
}

// QuoteTotal holds the session totals of a quote; TradeVolume is in lots.
type QuoteTotal struct {
	TradeVolume fixedpoint.Value `json:"tradeVolume"`
}

// Quote is the quote of one contract in one session. LastTrade is absent before the first trade.
type Quote struct {
	Date        string           `json:"date"`
	Type        string           `json:"type"`
	Exchange    string           `json:"exchange"`
	Symbol      string           `json:"symbol"`
	Name        string           `json:"name"`
	OpenPrice   fixedpoint.Value `json:"openPrice"`
	HighPrice   fixedpoint.Value `json:"highPrice"`
	LowPrice    fixedpoint.Value `json:"lowPrice"`
	ClosePrice  fixedpoint.Value `json:"closePrice"`
	LastPrice   fixedpoint.Value `json:"lastPrice"`
	Total       QuoteTotal       `json:"total"`
	LastTrade   *LastTrade       `json:"lastTrade"`
	LastUpdated MicrosecondTime  `json:"lastUpdated"`
}

// GetQuoteRequest queries the quote of a contract, e.g. TXF1! for the continuous near month;
// session "afterhours" gives the night session.
//
//go:generate requestgen -method GET -url intraday/quote/:symbol -type GetQuoteRequest -responseType .Quote
type GetQuoteRequest struct {
	client  requestgen.AuthenticatedAPIClient
	symbol  string  `param:"symbol,slug,required"`
	session *string `param:"session,query"`
}

// NewGetQuoteRequest takes the symbol here: the generated Do does not reject a missing one.
func (c *RestClient) NewGetQuoteRequest(symbol string) *GetQuoteRequest {
	return &GetQuoteRequest{client: c, symbol: symbol}
}
