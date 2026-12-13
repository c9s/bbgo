package krakenapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

// ExtendedBalance is an entry of /private/BalanceEx, keyed by the internal asset name (XXBT,
// ZUSD). The keys can also carry a suffix for funds that are not spot balances, e.g. XXBT.F
// (Kraken Rewards) or DOT.S (staked).
type ExtendedBalance struct {
	// Balance is the total balance, HoldTrade the part held by open orders.
	Balance   fixedpoint.Value `json:"balance"`
	HoldTrade fixedpoint.Value `json:"hold_trade"`

	// Credit and CreditUsed are only present on accounts with a credit line.
	Credit     fixedpoint.Value `json:"credit"`
	CreditUsed fixedpoint.Value `json:"credit_used"`
}

type ExtendedBalanceMap map[string]ExtendedBalance

// GetBalanceExRequest queries the balances including the amount held by open orders.
// Unlike Balance, it does not accept assetVersion: the keys are always internal names.
//
//go:generate PostRequest -url "/0/private/BalanceEx" -type GetBalanceExRequest -responseDataType .ExtendedBalanceMap
type GetBalanceExRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetBalanceExRequest() *GetBalanceExRequest {
	return &GetBalanceExRequest{client: c}
}
