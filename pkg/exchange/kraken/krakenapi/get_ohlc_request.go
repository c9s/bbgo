package krakenapi

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/c9s/requestgen"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Result

// OHLCResult is the result of /public/OHLC. The pair key comes next to the "last" cursor:
//
//	{"XXBTZUSD": [[...], ...], "last": 1797166800}
//
// The newest candle is the current, not yet committed one.
type OHLCResult struct {
	Pair    string
	Candles []OHLC

	// Last is the start time of the last committed candle; pass it as since to poll.
	Last int64
}

func (r *OHLCResult) UnmarshalJSON(data []byte) error {
	pairs, last, err := pairKeyedResult(data)
	if err != nil {
		return err
	}

	if len(pairs) != 1 {
		return fmt.Errorf("invalid ohlc result: expected one pair, got %d", len(pairs))
	}

	if len(last) > 0 {
		if err := json.Unmarshal(last, &r.Last); err != nil {
			return fmt.Errorf("invalid ohlc last %s: %w", last, err)
		}
	}

	for pair, raw := range pairs {
		r.Pair = pair
		if err := json.Unmarshal(raw, &r.Candles); err != nil {
			return err
		}
	}

	return nil
}

// GetOHLCRequest queries candles. It returns at most the 720 most recent candles of the
// interval, whatever since is: older data is not available through this endpoint.
//
//go:generate GetRequest -url "/0/public/OHLC" -type GetOHLCRequest -responseDataType .OHLCResult -rateLimiter 1+1/1s
type GetOHLCRequest struct {
	client requestgen.APIClient

	pair string `param:"pair,required"`

	interval *OHLCInterval `param:"interval"`

	since *time.Time `param:"since,seconds"`

	assetVersion *AssetVersion `param:"assetVersion"`
}

func (c *RestClient) NewGetOHLCRequest(pair string) *GetOHLCRequest {
	return &GetOHLCRequest{client: c, pair: pair}
}
