package types

import (
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// FuturesFundingInfo is the funding rate setting of a perpetual contract.
//
// Source mapping:
//   - Binance /fapi/v1/fundingInfo: adjustedFundingRateCap -> FundingRateCap,
//     adjustedFundingRateFloor -> FundingRateFloor, updateTime -> UpdateTime
//   - OKX /api/v5/public/funding-rate: maxFundingRate -> FundingRateCap, minFundingRate -> FundingRateFloor,
//     nextFundingTime - fundingTime -> FundingIntervalHours, ts -> UpdateTime
type FuturesFundingInfo struct {
	Exchange ExchangeName `json:"exchange"`

	// Symbol is the exchange-normalized symbol, e.g. BTCUSDT
	Symbol string `json:"symbol"`

	FundingRateCap       fixedpoint.Value `json:"fundingRateCap"`
	FundingRateFloor     fixedpoint.Value `json:"fundingRateFloor"`
	FundingIntervalHours int              `json:"fundingIntervalHours"`

	// UpdateTime is zero when the exchange does not report it
	UpdateTime time.Time `json:"updateTime"`
}

// FuturesTakerBuySellVolume is the taker volume of a perpetual contract in one period.
//
// Source mapping:
//   - Binance /futures/data/takerlongshortRatio: timestamp -> Time, the other names are the same
//   - OKX /api/v5/rubik/stat/taker-volume-contract: rows of [ts, sellVol, buyVol], sell comes first.
//     The default unit is contracts, unit=0 returns the base asset. BuySellRatio has to be computed.
type FuturesTakerBuySellVolume struct {
	Exchange ExchangeName `json:"exchange"`

	// Symbol is the exchange-normalized symbol, e.g. BTCUSDT
	Symbol string `json:"symbol"`

	// BuySellRatio is BuyVol / SellVol
	BuySellRatio fixedpoint.Value `json:"buySellRatio"`

	// BuyVol and SellVol are in the base asset, not in contracts or in the quote asset
	BuyVol  fixedpoint.Value `json:"buyVol"`
	SellVol fixedpoint.Value `json:"sellVol"`

	// Time is the start of the period
	Time time.Time `json:"time"`
}
