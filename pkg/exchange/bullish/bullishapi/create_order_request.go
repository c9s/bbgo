package bullishapi

import (
	"github.com/c9s/requestgen"
)

// CommandResponse acknowledges a command. It does not mean the command was executed: an
// acknowledged order can still be rejected. orderId and clientOrderId are null in the reply to
// the cancel-all commands.
type CommandResponse struct {
	Message       string `json:"message"`
	RequestID     string `json:"requestId"`
	OrderID       string `json:"orderId"`
	ClientOrderID string `json:"clientOrderId"`
}

// CreateOrderRequest submits a V3CreateOrder command.
//
//go:generate requestgen -method POST -url "/trading-api/v2/orders" -type CreateOrderRequest -responseType .CommandResponse
type CreateOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	commandType      CommandType `param:"commandType,required"`
	tradingAccountID string      `param:"tradingAccountId,required"`
	symbol           string      `param:"symbol,required"`
	orderType        OrderType   `param:"type,required"`
	side             Side        `param:"side,required"`
	quantity         string      `param:"quantity,required"`
	timeInForce      TimeInForce `param:"timeInForce,required"`

	price         *string `param:"price"`
	stopPrice     *string `param:"stopPrice"`
	clientOrderID *string `param:"clientOrderId"`
	allowBorrow   *bool   `param:"allowBorrow"`
}

func (c *RestClient) NewCreateOrderRequest(tradingAccountID string) *CreateOrderRequest {
	return &CreateOrderRequest{
		client:           c,
		commandType:      CommandTypeCreateOrder,
		tradingAccountID: tradingAccountID,
		timeInForce:      TimeInForceGTC,
	}
}
