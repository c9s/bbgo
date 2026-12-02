package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"time"

	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func (c *Client) NewGetMarginLiquidationHistoryRequest() *GetMarginLiquidationHistoryRequest {
	return &GetMarginLiquidationHistoryRequest{client: c}
}

type LiquidationRecord struct {
	SN              string                     `json:"sn"`
	AdRatio         fixedpoint.Value           `json:"ad_ratio"`
	ExpectedAdRatio fixedpoint.Value           `json:"expected_ad_ratio"`
	CreatedAt       types.MillisecondTimestamp `json:"created_at"`
	State           LiquidationState           `json:"state"`
}

// LiquidationRepayment is a repayment made by a liquidation.
type LiquidationRepayment struct {
	Currency  string           `json:"currency"`
	Amount    fixedpoint.Value `json:"amount"`
	Principal fixedpoint.Value `json:"principal"`
	Interest  fixedpoint.Value `json:"interest"`
	State     string           `json:"state"`
}

// ForcedLiquidation is one order a liquidation placed.
type ForcedLiquidation struct {
	Market      string                `json:"market"`
	Type        string                `json:"type"` // buy or sell
	Price       fixedpoint.Value      `json:"price"`
	Volume      fixedpoint.Value      `json:"volume"`
	Fee         fixedpoint.Value      `json:"fee"`
	FeeCurrency string                `json:"fee_currency"`
	Repayment   *LiquidationRepayment `json:"repayment"`
}

// LiquidationDetail is a LiquidationRecord with its repayments and orders.
type LiquidationDetail struct {
	LiquidationRecord

	Repayments   []LiquidationRepayment `json:"repayments"`
	Liquidations []ForcedLiquidation    `json:"liquidations"`
}

type LiquidationState string

const (
	LiquidationStateProcessing LiquidationState = "processing"
	LiquidationStateDebt       LiquidationState = "debt"
	LiquidationStateLiquidated LiquidationState = "liquidated"
)

//go:generate GetRequest -url "/api/v3/wallet/m/liquidations" -type GetMarginLiquidationHistoryRequest -responseType []LiquidationRecord
type GetMarginLiquidationHistoryRequest struct {
	client    requestgen.AuthenticatedAPIClient
	startTime *time.Time `param:"startTime,milliseconds"`
	endTime   *time.Time `param:"endTime,milliseconds"`

	// timestamp and order are the documented v3 pagination parameters:
	// records created at or before timestamp (desc) or at or after it (asc).
	// startTime and endTime above are kept for backward compatibility.
	timestamp *time.Time `param:"timestamp,milliseconds"`
	order     *string    `param:"order" validValues:"asc,desc"`

	limit *int `param:"limit"`
}
