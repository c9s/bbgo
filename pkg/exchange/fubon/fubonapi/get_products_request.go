package fubonapi

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/requestgen"
)

// Product is a product of the product list. ContractSize is the contract multiplier.
type Product struct {
	Symbol          string           `json:"symbol"`
	Type            string           `json:"type"`
	Name            string           `json:"name"`
	ContractSize    fixedpoint.Value `json:"contractSize"`
	TradingCurrency string           `json:"tradingCurrency"`
	StatusCode      string           `json:"statusCode"`
	ContractType    string           `json:"contractType"`
}

// ProductsResponse is the answer of intraday/products.
type ProductsResponse struct {
	Type     string    `json:"type"`
	Exchange string    `json:"exchange"`
	Session  Session   `json:"session"`
	Data     []Product `json:"data"`
}

// GetProductsRequest queries the product list, e.g. of type FUTURE.
//
//go:generate requestgen -method GET -url intraday/products -type GetProductsRequest -responseType .ProductsResponse
type GetProductsRequest struct {
	client      requestgen.AuthenticatedAPIClient
	productType string   `param:"type,query,required"`
	session     *Session `param:"session,query"`
	exchange    *string  `param:"exchange,query"`
}

func (c *RestClient) NewGetProductsRequest() *GetProductsRequest {
	return &GetProductsRequest{client: c}
}
