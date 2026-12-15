package krakenfuturesapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST

// SendStatus is the outcome of sendorder. The response is a "success" whenever the request was
// assessed, so Status says whether the order was placed: placed, partiallyFilled or filled, or
// the rejection, e.g. insufficientAvailableFunds or postWouldExecute.
type SendStatus struct {
	OrderID      string       `json:"order_id"`
	CliOrdID     string       `json:"cliOrdId"`
	Status       string       `json:"status"`
	ReceivedTime *time.Time   `json:"receivedTime"`
	OrderEvents  []OrderEvent `json:"orderEvents"`
}

// The statuses of SendStatus that mean the order was accepted.
const (
	SendStatusPlaced          = "placed"
	SendStatusPartiallyFilled = "partiallyFilled"
	SendStatusFilled          = "filled"
)

// Accepted reports whether the order was placed (and possibly filled).
func (s SendStatus) Accepted() bool {
	switch s.Status {
	case SendStatusPlaced, SendStatusPartiallyFilled, SendStatusFilled:
		return true
	}
	return false
}

// OrderEvent is an event of an order request: PLACE, CANCEL, EDIT, REJECT or EXECUTION.
type OrderEvent struct {
	Type string `json:"type"`

	// Order is set for PLACE, CANCEL and REJECT; OrderPriorExecution for EXECUTION.
	Order               *EventOrder `json:"order"`
	OrderPriorExecution *EventOrder `json:"orderPriorExecution"`

	UID    string `json:"uid"`
	Reason string `json:"reason"`

	// the execution of an EXECUTION event
	ExecutionID string           `json:"executionId"`
	Price       fixedpoint.Value `json:"price"`
	Amount      fixedpoint.Value `json:"amount"`
}

// EventOrder is an order as the order events describe it.
type EventOrder struct {
	OrderID             string           `json:"orderId"`
	CliOrdID            string           `json:"cliOrdId"`
	Type                string           `json:"type"`
	Symbol              string           `json:"symbol"`
	Side                Side             `json:"side"`
	Quantity            fixedpoint.Value `json:"quantity"`
	Filled              fixedpoint.Value `json:"filled"`
	LimitPrice          fixedpoint.Value `json:"limitPrice"`
	ReduceOnly          bool             `json:"reduceOnly"`
	Timestamp           *time.Time       `json:"timestamp"`
	LastUpdateTimestamp *time.Time       `json:"lastUpdateTimestamp"`
}

type SendOrderResponse struct {
	APIResponse
	SendStatus SendStatus `json:"sendStatus"`
}

// SendOrderRequest places an order. size and the prices are decimal strings, formatted to the
// contract's precision by the caller.
//
//go:generate PostRequest -url "/derivatives/api/v3/sendorder" -type SendOrderRequest -responseType .SendOrderResponse
type SendOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	orderType OrderType `param:"orderType,required"`
	symbol    string    `param:"symbol,required"`
	side      Side      `param:"side,required"`
	size      string    `param:"size,required"`

	limitPrice *string `param:"limitPrice"`
	stopPrice  *string `param:"stopPrice"`

	// cliOrdId is a client order id of at most 100 characters.
	cliOrdID *string `param:"cliOrdId"`

	triggerSignal *TriggerSignal `param:"triggerSignal"`
	reduceOnly    *bool          `param:"reduceOnly"`
}

func (c *RestClient) NewSendOrderRequest() *SendOrderRequest {
	return &SendOrderRequest{client: c}
}

// CancelStatus is the outcome of cancelorder: cancelled, filled or notFound.
type CancelStatus struct {
	OrderID      string       `json:"order_id"`
	CliOrdID     string       `json:"cliOrdId"`
	Status       string       `json:"status"`
	ReceivedTime *time.Time   `json:"receivedTime"`
	OrderEvents  []OrderEvent `json:"orderEvents"`
}

// The statuses of CancelStatus.
const (
	CancelStatusCancelled = "cancelled"
	CancelStatusFilled    = "filled"
	CancelStatusNotFound  = "notFound"
)

type CancelOrderResponse struct {
	APIResponse
	CancelStatus CancelStatus `json:"cancelStatus"`
}

// CancelOrderRequest cancels an order by order id or by client order id.
//
//go:generate PostRequest -url "/derivatives/api/v3/cancelorder" -type CancelOrderRequest -responseType .CancelOrderResponse
type CancelOrderRequest struct {
	client requestgen.AuthenticatedAPIClient

	orderID  *string `param:"order_id"`
	cliOrdID *string `param:"cliOrdId"`
}

func (c *RestClient) NewCancelOrderRequest() *CancelOrderRequest {
	return &CancelOrderRequest{client: c}
}

// CancelAllStatus is the outcome of cancelallorders: cancelled or noOrdersToCancel.
type CancelAllStatus struct {
	Status          string `json:"status"`
	CancelOnly      string `json:"cancelOnly"`
	CancelledOrders []struct {
		OrderID  string `json:"order_id"`
		CliOrdID string `json:"cliOrdId"`
	} `json:"cancelledOrders"`
}

type CancelAllOrdersResponse struct {
	APIResponse
	CancelStatus CancelAllStatus `json:"cancelStatus"`
}

// CancelAllOrdersRequest cancels the open orders of a symbol, or every open order.
//
//go:generate PostRequest -url "/derivatives/api/v3/cancelallorders" -type CancelAllOrdersRequest -responseType .CancelAllOrdersResponse
type CancelAllOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient

	symbol *string `param:"symbol"`
}

func (c *RestClient) NewCancelAllOrdersRequest() *CancelAllOrdersRequest {
	return &CancelAllOrdersRequest{client: c}
}

// OpenOrder is an entry of /openorders.
type OpenOrder struct {
	OrderID        string           `json:"order_id"`
	CliOrdID       string           `json:"cliOrdId"`
	Status         string           `json:"status"` // untouched or partiallyFilled
	Side           Side             `json:"side"`
	OrderType      string           `json:"orderType"` // lmt, stop or take_profit
	Symbol         string           `json:"symbol"`
	LimitPrice     fixedpoint.Value `json:"limitPrice"`
	StopPrice      fixedpoint.Value `json:"stopPrice"`
	FilledSize     fixedpoint.Value `json:"filledSize"`
	UnfilledSize   fixedpoint.Value `json:"unfilledSize"`
	ReduceOnly     bool             `json:"reduceOnly"`
	TriggerSignal  string           `json:"triggerSignal"`
	LastUpdateTime *time.Time       `json:"lastUpdateTime"`
	ReceivedTime   *time.Time       `json:"receivedTime"`
}

type OpenOrdersResponse struct {
	APIResponse
	OpenOrders []OpenOrder `json:"openOrders"`
}

//go:generate GetRequest -url "/derivatives/api/v3/openorders" -type GetOpenOrdersRequest -responseType .OpenOrdersResponse
type GetOpenOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetOpenOrdersRequest() *GetOpenOrdersRequest {
	return &GetOpenOrdersRequest{client: c}
}

// OrderStatusOrder is the order of an /orders/status entry.
type OrderStatusOrder struct {
	Type                string           `json:"type"` // ORDER or TRIGGER_ORDER
	OrderID             string           `json:"orderId"`
	CliOrdID            string           `json:"cliOrdId"`
	Symbol              string           `json:"symbol"`
	Side                Side             `json:"side"`
	Quantity            fixedpoint.Value `json:"quantity"`
	Filled              fixedpoint.Value `json:"filled"`
	LimitPrice          fixedpoint.Value `json:"limitPrice"`
	ReduceOnly          bool             `json:"reduceOnly"`
	Timestamp           *time.Time       `json:"timestamp"`
	LastUpdateTimestamp *time.Time       `json:"lastUpdateTimestamp"`

	PriceTriggerOptions *struct {
		TriggerPrice  fixedpoint.Value `json:"triggerPrice"`
		TriggerSide   string           `json:"triggerSide"`
		TriggerSignal string           `json:"triggerSignal"`
	} `json:"priceTriggerOptions"`
}

// The statuses of an /orders/status entry.
const (
	OrderStatusEnteredBook              = "ENTERED_BOOK"
	OrderStatusFullyExecuted            = "FULLY_EXECUTED"
	OrderStatusRejected                 = "REJECTED"
	OrderStatusCancelled                = "CANCELLED"
	OrderStatusTriggerPlaced            = "TRIGGER_PLACED"
	OrderStatusTriggerActivationFailure = "TRIGGER_ACTIVATION_FAILURE"
)

type OrderStatus struct {
	Order        OrderStatusOrder `json:"order"`
	Status       string           `json:"status"`
	UpdateReason string           `json:"updateReason"`
	Error        string           `json:"error"`
}

type OrdersStatusResponse struct {
	APIResponse
	Orders []OrderStatus `json:"orders"`
}

// GetOrdersStatusRequest queries orders by order id or client order id. Only the orders still
// known to the trading engine are returned (open, or closed recently); older ones come from
// the history api.
//
//go:generate PostRequest -url "/derivatives/api/v3/orders/status" -type GetOrdersStatusRequest -responseType .OrdersStatusResponse
type GetOrdersStatusRequest struct {
	client requestgen.AuthenticatedAPIClient

	orderIDs  []string `param:"orderIds"`
	cliOrdIDs []string `param:"cliOrdIds"`
}

func (c *RestClient) NewGetOrdersStatusRequest() *GetOrdersStatusRequest {
	return &GetOrdersStatusRequest{client: c}
}

// Fill is an entry of /fills.
type Fill struct {
	FillID      string           `json:"fill_id"`
	OrderID     string           `json:"order_id"`
	CliOrdID    string           `json:"cliOrdId"`
	Symbol      string           `json:"symbol"`
	Side        Side             `json:"side"`
	Price       fixedpoint.Value `json:"price"`
	Size        fixedpoint.Value `json:"size"`
	FillTime    time.Time        `json:"fillTime"`
	FillType    string           `json:"fillType"` // maker, taker, liquidation, ...
	RealizedPnl fixedpoint.Value `json:"realized_pnl"`

	// SequenceID is the per-market sequential trade id.
	SequenceID string `json:"sequence_id"`
}

type FillsResponse struct {
	APIResponse
	Fills []Fill `json:"fills"`
}

// GetFillsRequest returns the 100 most recent fills, or the 100 before lastFillTime (an ISO
// 8601 time), newest first. The fills carry no fee: the fees are in the history executions.
//
//go:generate GetRequest -url "/derivatives/api/v3/fills" -type GetFillsRequest -responseType .FillsResponse
type GetFillsRequest struct {
	client requestgen.AuthenticatedAPIClient

	lastFillTime *string `param:"lastFillTime,query"`
}

func (c *RestClient) NewGetFillsRequest() *GetFillsRequest {
	return &GetFillsRequest{client: c}
}
