package bullishapi

import (
	"github.com/c9s/requestgen"
)

// AmendOrderRequest submits a V1AmendOrder command, which changes the price, the quantity or
// the type (LIMIT / POST_ONLY) of an unfilled open GTC limit order.
//
//go:generate requestgen -method POST -url "/trading-api/v2/command" -type AmendOrderRequest -responseType .CommandResponse
type AmendOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	commandType      CommandType `param:"commandType,required"`
	tradingAccountID string      `param:"tradingAccountId,required"`
	symbol           string      `param:"symbol,required"`

	orderID       *string    `param:"orderId"`
	clientOrderID *string    `param:"clientOrderId"`
	price         *string    `param:"price"`
	quantity      *string    `param:"quantity"`
	orderType     *OrderType `param:"type"`
}

func (c *RestClient) NewAmendOrderRequest(tradingAccountID, symbol string) *AmendOrderRequest {
	return &AmendOrderRequest{
		client:           c,
		commandType:      CommandTypeAmendOrder,
		tradingAccountID: tradingAccountID,
		symbol:           symbol,
	}
}
