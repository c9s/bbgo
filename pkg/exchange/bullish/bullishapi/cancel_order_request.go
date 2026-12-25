package bullishapi

import (
	"github.com/c9s/requestgen"
)

// CancelOrderRequest submits a V3CancelOrder command, for the order given by its order id or
// its client order id.
//
//go:generate requestgen -method POST -url "/trading-api/v2/command" -type CancelOrderRequest -responseType .CommandResponse
type CancelOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	commandType      CommandType `param:"commandType,required"`
	tradingAccountID string      `param:"tradingAccountId,required"`
	symbol           string      `param:"symbol,required"`

	orderID       *string `param:"orderId"`
	clientOrderID *string `param:"clientOrderId"`
}

func (c *RestClient) NewCancelOrderRequest(tradingAccountID, symbol string) *CancelOrderRequest {
	return &CancelOrderRequest{
		client:           c,
		commandType:      CommandTypeCancelOrder,
		tradingAccountID: tradingAccountID,
		symbol:           symbol,
	}
}

// CancelAllOrdersRequest submits a V1CancelAllOrders command, which cancels the open orders
// of every market.
//
//go:generate requestgen -method POST -url "/trading-api/v2/command" -type CancelAllOrdersRequest -responseType .CommandResponse
type CancelAllOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient

	commandType      CommandType `param:"commandType,required"`
	tradingAccountID string      `param:"tradingAccountId,required"`
}

func (c *RestClient) NewCancelAllOrdersRequest(tradingAccountID string) *CancelAllOrdersRequest {
	return &CancelAllOrdersRequest{
		client:           c,
		commandType:      CommandTypeCancelAllOrders,
		tradingAccountID: tradingAccountID,
	}
}

// CancelAllOrdersByMarketRequest submits a V1CancelAllOrdersByMarket command, which cancels
// the open orders of one market.
//
//go:generate requestgen -method POST -url "/trading-api/v2/command" -type CancelAllOrdersByMarketRequest -responseType .CommandResponse
type CancelAllOrdersByMarketRequest struct {
	client requestgen.AuthenticatedAPIClient

	commandType      CommandType `param:"commandType,required"`
	tradingAccountID string      `param:"tradingAccountId,required"`
	symbol           string      `param:"symbol,required"`
}

func (c *RestClient) NewCancelAllOrdersByMarketRequest(tradingAccountID, symbol string) *CancelAllOrdersByMarketRequest {
	return &CancelAllOrdersByMarketRequest{
		client:           c,
		commandType:      CommandTypeCancelAllOrdersByMarket,
		tradingAccountID: tradingAccountID,
		symbol:           symbol,
	}
}
