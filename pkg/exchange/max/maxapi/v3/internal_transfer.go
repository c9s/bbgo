package v3

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type InternalTransferSide string

const (
	InternalTransferSideIn  InternalTransferSide = "in"
	InternalTransferSideOut InternalTransferSide = "out"
)

// InternalTransfer is a transfer between MAX members.
type InternalTransfer struct {
	UUID      string                     `json:"uuid"`
	Currency  string                     `json:"currency"`
	Amount    fixedpoint.Value           `json:"amount"`
	CreatedAt types.MillisecondTimestamp `json:"created_at"`
	From      string                     `json:"from"`
	To        string                     `json:"to"`
	State     FundTransactionState       `json:"state"`
}
