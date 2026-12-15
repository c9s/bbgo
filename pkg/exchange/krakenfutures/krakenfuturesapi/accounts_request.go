package krakenfuturesapi

import (
	"encoding/json"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET

// FlexCurrency is a collateral currency of the multi-collateral (flex) wallet.
type FlexCurrency struct {
	// Quantity is the amount held, Value its USD value, Collateral the USD value usable as
	// margin (value * haircut), Available the margin available for trading, in the currency.
	Quantity   fixedpoint.Value `json:"quantity"`
	Value      fixedpoint.Value `json:"value"`
	Collateral fixedpoint.Value `json:"collateral"`
	Available  fixedpoint.Value `json:"available"`
}

// FlexAccount is the multi-collateral margin wallet, which margins every flexible_futures (PF_
// and FF_) contract. Every figure but the currencies is in USD.
type FlexAccount struct {
	Type       string                  `json:"type"`
	Currencies map[string]FlexCurrency `json:"currencies"`

	InitialMargin           fixedpoint.Value `json:"initialMargin"`
	InitialMarginWithOrders fixedpoint.Value `json:"initialMarginWithOrders"`
	MaintenanceMargin       fixedpoint.Value `json:"maintenanceMargin"`
	BalanceValue            fixedpoint.Value `json:"balanceValue"`
	PortfolioValue          fixedpoint.Value `json:"portfolioValue"`
	CollateralValue         fixedpoint.Value `json:"collateralValue"`
	PnL                     fixedpoint.Value `json:"pnl"`
	FuturesPnL              fixedpoint.Value `json:"futuresPnl"`
	UnrealizedFunding       fixedpoint.Value `json:"unrealizedFunding"`
	TotalUnrealized         fixedpoint.Value `json:"totalUnrealized"`
	TotalUnrealizedAsMargin fixedpoint.Value `json:"totalUnrealizedAsMargin"`
	AvailableMargin         fixedpoint.Value `json:"availableMargin"`
	MarginEquity            fixedpoint.Value `json:"marginEquity"`
}

// CashAccount is the cash (holding) wallet: funds transferred in, not usable as margin.
type CashAccount struct {
	Type     string                      `json:"type"`
	Balances map[string]fixedpoint.Value `json:"balances"`
}

// Accounts is the accounts object of /accounts: the cash wallet, the flex wallet, and the
// legacy single-collateral margin wallets keyed by their account symbol (fi_xbtusd), which no
// longer trade anything and are kept raw.
type Accounts struct {
	Cash   *CashAccount
	Flex   *FlexAccount
	Margin map[string]json.RawMessage
}

func (a *Accounts) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	a.Margin = map[string]json.RawMessage{}
	for k, v := range raw {
		switch k {
		case "cash":
			a.Cash = &CashAccount{}
			if err := json.Unmarshal(v, a.Cash); err != nil {
				return err
			}
		case "flex":
			a.Flex = &FlexAccount{}
			if err := json.Unmarshal(v, a.Flex); err != nil {
				return err
			}
		default:
			a.Margin[k] = v
		}
	}

	return nil
}

type AccountsResponse struct {
	APIResponse
	Accounts Accounts `json:"accounts"`
}

//go:generate GetRequest -url "/derivatives/api/v3/accounts" -type GetAccountsRequest -responseType .AccountsResponse
type GetAccountsRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetAccountsRequest() *GetAccountsRequest {
	return &GetAccountsRequest{client: c}
}
