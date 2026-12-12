package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

//go:generate GetRequest -url "/api/v3/deposit_address" -type GetDepositAddressRequest -responseType .DepositAddress
type GetDepositAddressRequest struct {
	client requestgen.AuthenticatedAPIClient

	// currencyVersion is a CurrencyNetwork.ID, e.g. "trc20usdt"; see GetCurrenciesRequest.
	currencyVersion string `param:"currency_version,required"`
}

func (c *Client) NewGetDepositAddressRequest(currencyVersion string) *GetDepositAddressRequest {
	return &GetDepositAddressRequest{client: c, currencyVersion: currencyVersion}
}
