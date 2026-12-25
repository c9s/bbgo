package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types/strint"
)

// TradeFeeRate is the fee of a trading account for the markets of one fee group.
type TradeFeeRate struct {
	FeeGroupID strint.Int64     `json:"feeGroupId"`
	MakerFee   fixedpoint.Value `json:"makerFee"`
	TakerFee   fixedpoint.Value `json:"takerFee"`
}

// TradingAccount is a trading account the api key has access to. The boolean flags are
// strings on the wire ("true" / "false").
type TradingAccount struct {
	TradingAccountID          string `json:"tradingAccountId"`
	TradingAccountName        string `json:"tradingAccountName"`
	TradingAccountDescription string `json:"tradingAccountDescription"`

	IsPrimaryAccount string `json:"isPrimaryAccount"`
	IsBorrowing      string `json:"isBorrowing"`
	IsLending        string `json:"isLending"`
	IsDefaulted      string `json:"isDefaulted"`

	RateLimitToken string `json:"rateLimitToken"`

	TradeFeeRate []TradeFeeRate `json:"tradeFeeRate"`

	TotalCollateralUSD  fixedpoint.Value `json:"totalCollateralUSD"`
	TotalBorrowedUSD    fixedpoint.Value `json:"totalBorrowedUSD"`
	TotalLiabilitiesUSD fixedpoint.Value `json:"totalLiabilitiesUSD"`
	InitialMarginUSD    fixedpoint.Value `json:"initialMarginUSD"`
	MaxInitialLeverage  fixedpoint.Value `json:"maxInitialLeverage"`
}

func (a TradingAccount) Primary() bool {
	return a.IsPrimaryAccount == "true"
}

//go:generate requestgen -method GET -url "/trading-api/v1/accounts/trading-accounts" -type GetTradingAccountsRequest -responseType []TradingAccount
type GetTradingAccountsRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetTradingAccountsRequest() *GetTradingAccountsRequest {
	return &GetTradingAccountsRequest{client: c}
}
