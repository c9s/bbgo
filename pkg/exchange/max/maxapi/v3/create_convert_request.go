package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

// CreateConvertRequest converts fromCurrency into toCurrency at the quoted rate.
//
//go:generate PostRequest -url "/api/v3/convert" -type CreateConvertRequest -responseType .ConvertOrder
type CreateConvertRequest struct {
	client requestgen.AuthenticatedAPIClient

	fromCurrency string `param:"from_currency,required"`
	toCurrency   string `param:"to_currency,required"`

	// set exactly one of fromAmount and toAmount
	fromAmount *string `param:"from_amount"`
	toAmount   *string `param:"to_amount"`
}

func (c *Client) NewCreateConvertRequest(fromCurrency, toCurrency string) *CreateConvertRequest {
	return &CreateConvertRequest{client: c, fromCurrency: fromCurrency, toCurrency: toCurrency}
}
