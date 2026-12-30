package okexapi

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

//go:generate -command GetRequest requestgen -method GET -responseType .APIResponse -responseDataField Data
//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Data

// BillType is the type of an account bill.
// The full list is available from GET /api/v5/account/subtypes; only the types in use are defined here.
type BillType string

const (
	BillTypeFundingFee BillType = "8"
)

type BillSubType string

const (
	BillSubTypeFundingFeeExpense BillSubType = "173"
	BillSubTypeFundingFeeIncome  BillSubType = "174"
)

// Bill is a record that changed the balance of the trading account
type Bill struct {
	BillId  string      `json:"billId"`
	Type    BillType    `json:"type"`
	SubType BillSubType `json:"subType"`

	InstrumentType InstrumentType `json:"instType"`
	InstrumentId   string         `json:"instId"`
	Currency       string         `json:"ccy"`
	MarginMode     MarginMode     `json:"mgnMode"`

	// BalanceChange is the balance change at the account level
	BalanceChange fixedpoint.Value `json:"balChg"`

	// PositionBalanceChange is the balance change at the position level
	PositionBalanceChange fixedpoint.Value `json:"posBalChg"`

	// Pnl is the signed payment for the funding fee bills
	Pnl fixedpoint.Value `json:"pnl"`
	Fee fixedpoint.Value `json:"fee"`

	TradeId string `json:"tradeId"`
	Notes   string `json:"notes"`

	Timestamp types.MillisecondTimestamp `json:"ts"`
}

// GetAccountBillsArchiveRequest queries the bills of the last 3 months, the most recent first.
//
//go:generate GetRequest -url "/api/v5/account/bills-archive" -type GetAccountBillsArchiveRequest -responseDataType []Bill -rateLimiter 1+5/2s
type GetAccountBillsArchiveRequest struct {
	client requestgen.AuthenticatedAPIClient

	instrumentType *InstrumentType `param:"instType,query"`
	instrumentID   *string         `param:"instId,query"`
	billType       *BillType       `param:"type,query"`
	billSubType    *BillSubType    `param:"subType,query"`

	// after returns the records earlier than the given bill ID
	after *string `param:"after,query"`
	// before returns the records newer than the given bill ID
	before *string `param:"before,query"`

	startTime *time.Time `param:"begin,query,milliseconds"`
	endTime   *time.Time `param:"end,query,milliseconds"`

	// limit for data size per page. Default: 100, max: 100
	limit *uint64 `param:"limit,query"`
}

func (c *RestClient) NewGetAccountBillsArchiveRequest() *GetAccountBillsArchiveRequest {
	return &GetAccountBillsArchiveRequest{
		client: c,
	}
}
