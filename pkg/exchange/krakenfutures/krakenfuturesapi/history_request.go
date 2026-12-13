package krakenfuturesapi

import (
	"encoding/json"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command GetRequest requestgen -method GET

// HistoryOrder is an order as the history api describes it. Its numbers are decimal strings,
// its times unix milliseconds, and its direction and order type are capitalised (Buy, Limit),
// unlike the /derivatives api.
type HistoryOrder struct {
	UID                 string           `json:"uid"`
	AccountUID          string           `json:"accountUid"`
	Tradeable           string           `json:"tradeable"`
	Direction           string           `json:"direction"` // Buy, Sell
	Quantity            fixedpoint.Value `json:"quantity"`
	Filled              fixedpoint.Value `json:"filled"`
	Timestamp           MillisecondTime  `json:"timestamp"`
	LimitPrice          fixedpoint.Value `json:"limitPrice"`
	OrderType           string           `json:"orderType"` // Limit, IoC, Post, Market, Stop, ...
	ClientID            string           `json:"clientId"`
	ReduceOnly          bool             `json:"reduceOnly"`
	LastUpdateTimestamp MillisecondTime  `json:"lastUpdateTimestamp"`
}

// HistoryExecution is an execution of the account.
type HistoryExecution struct {
	UID           string           `json:"uid"`
	Order         HistoryOrder     `json:"order"`
	Timestamp     MillisecondTime  `json:"timestamp"`
	Quantity      fixedpoint.Value `json:"quantity"`
	Price         fixedpoint.Value `json:"price"`
	MarkPrice     fixedpoint.Value `json:"markPrice"`
	ExecutionType string           `json:"executionType"` // maker, taker
	LimitFilled   bool             `json:"limitFilled"`
	USDValue      fixedpoint.Value `json:"usdValue"`
	OrderData     struct {
		Fee          fixedpoint.Value `json:"fee"`
		PositionSize fixedpoint.Value `json:"positionSize"`
		RealizedPnl  fixedpoint.Value `json:"realizedPnl"`
	} `json:"orderData"`
}

type ExecutionElement struct {
	UID       string          `json:"uid"`
	Timestamp MillisecondTime `json:"timestamp"`
	Event     struct {
		Execution struct {
			Execution HistoryExecution `json:"execution"`
		} `json:"execution"`
	} `json:"event"`
}

type ExecutionEventsResponse struct {
	AccountUID        string             `json:"accountUid"`
	Len               int                `json:"len"`
	Elements          []ExecutionElement `json:"elements"`
	ContinuationToken string             `json:"continuationToken"`
}

// GetExecutionEventsRequest lists the executions of the account. since and before are unix
// milliseconds; count is capped at 1000 by the server; a continuationToken continues a listing
// and needs the same sort.
//
//go:generate GetRequest -url "/api/history/v3/executions" -type GetExecutionEventsRequest -responseType .ExecutionEventsResponse
type GetExecutionEventsRequest struct {
	client requestgen.AuthenticatedAPIClient

	since             *int64     `param:"since,query"`
	before            *int64     `param:"before,query"`
	sort              *SortOrder `param:"sort,query"`
	continuationToken *string    `param:"continuation_token,query"`
	count             *int       `param:"count,query"`
	tradeable         *string    `param:"tradeable,query"`
}

func (c *RestClient) NewGetExecutionEventsRequest() *GetExecutionEventsRequest {
	return &GetExecutionEventsRequest{client: c}
}

// OrderEventPayload is the event of an order history element, exactly one field of which is
// set.
type OrderEventPayload struct {
	OrderPlaced *struct {
		Order  HistoryOrder `json:"order"`
		Reason string       `json:"reason"`
	} `json:"OrderPlaced"`

	OrderUpdated *struct {
		OldOrder HistoryOrder `json:"oldOrder"`
		NewOrder HistoryOrder `json:"newOrder"`
		Reason   string       `json:"reason"`
	} `json:"OrderUpdated"`

	OrderRejected *struct {
		Order      HistoryOrder `json:"order"`
		OrderError string       `json:"orderError"`
		Reason     string       `json:"reason"`
	} `json:"OrderRejected"`

	OrderCancelled *struct {
		Order  HistoryOrder `json:"order"`
		Reason string       `json:"reason"`
	} `json:"OrderCancelled"`

	OrderNotFound     json.RawMessage `json:"OrderNotFound"`
	OrderEditRejected json.RawMessage `json:"OrderEditRejected"`
}

type OrderElement struct {
	UID       string            `json:"uid"`
	Timestamp MillisecondTime   `json:"timestamp"`
	Event     OrderEventPayload `json:"event"`
}

type OrderEventsResponse struct {
	AccountUID        string         `json:"accountUid"`
	Len               int            `json:"len"`
	Elements          []OrderElement `json:"elements"`
	ContinuationToken string         `json:"continuationToken"`
}

// GetOrderEventsRequest lists the order events of the account: placements, updates (which
// include the fills: the new order's filled grows), cancellations and rejections. opened /
// closed select the orders placed / closed in the range.
//
//go:generate GetRequest -url "/api/history/v3/orders" -type GetOrderEventsRequest -responseType .OrderEventsResponse
type GetOrderEventsRequest struct {
	client requestgen.AuthenticatedAPIClient

	since             *int64     `param:"since,query"`
	before            *int64     `param:"before,query"`
	sort              *SortOrder `param:"sort,query"`
	continuationToken *string    `param:"continuation_token,query"`
	count             *int       `param:"count,query"`
	tradeable         *string    `param:"tradeable,query"`
	opened            *bool      `param:"opened,query"`
	closed            *bool      `param:"closed,query"`
}

func (c *RestClient) NewGetOrderEventsRequest() *GetOrderEventsRequest {
	return &GetOrderEventsRequest{client: c}
}
