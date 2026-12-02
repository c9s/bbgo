package v3

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// ConvertOrder is a convert (flash exchange) between two currencies.
type ConvertOrder struct {
	SN           string           `json:"sn"`
	FromCurrency string           `json:"from_currency"`
	FromAmount   fixedpoint.Value `json:"from_amount"`
	ToCurrency   string           `json:"to_currency"`
	// ToAmount is after the fee deduction.
	ToAmount    fixedpoint.Value `json:"to_amount"`
	Fee         fixedpoint.Value `json:"fee"`
	FeeCurrency string           `json:"fee_currency"`
	FeeInTWD    fixedpoint.Value `json:"fee_in_twd"`
	// CreatedAt is in seconds, unlike the other v3 timestamps.
	CreatedAt types.Timestamp `json:"created_at"`
}
