package bullishapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// AssetAccount is the balance of one asset in a trading account, from REST and from the
// assetAccounts WebSocket topic.
type AssetAccount struct {
	TradingAccountID   string                     `json:"tradingAccountId"`
	AssetID            string                     `json:"assetId"`
	AssetSymbol        string                     `json:"assetSymbol"`
	AvailableQuantity  fixedpoint.Value           `json:"availableQuantity"`
	LockedQuantity     fixedpoint.Value           `json:"lockedQuantity"`
	BorrowedQuantity   fixedpoint.Value           `json:"borrowedQuantity"`
	LoanedQuantity     fixedpoint.Value           `json:"loanedQuantity"`
	UpdatedAtTimestamp types.MillisecondTimestamp `json:"updatedAtTimestamp"`
}

//go:generate requestgen -method GET -url "/trading-api/v1/accounts/asset" -type GetAssetAccountsRequest -responseType []AssetAccount
type GetAssetAccountsRequest struct {
	client requestgen.AuthenticatedAPIClient

	tradingAccountID string `param:"tradingAccountId,required"`
}

func (c *RestClient) NewGetAssetAccountsRequest(tradingAccountID string) *GetAssetAccountsRequest {
	return &GetAssetAccountsRequest{client: c, tradingAccountID: tradingAccountID}
}
