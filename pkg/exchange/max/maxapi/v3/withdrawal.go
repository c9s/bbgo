package v3

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type WithdrawState string

const (
	WithdrawStateProcessing WithdrawState = "processing"
	WithdrawStateFailed     WithdrawState = "failed"
	WithdrawStateCanceled   WithdrawState = "canceled"
	WithdrawStateDone       WithdrawState = "done"
)

type TransactionType string

const (
	TransactionTypeExternal TransactionType = "external"
	TransactionTypeInternal TransactionType = "internal"
)

type Withdrawal struct {
	UUID            string                     `json:"uuid"`
	Currency        string                     `json:"currency"`
	NetworkProtocol string                     `json:"network_protocol"`
	Amount          fixedpoint.Value           `json:"amount"`
	Fee             fixedpoint.Value           `json:"fee"`
	FeeCurrency     string                     `json:"fee_currency"`
	Address         string                     `json:"to_address"`
	Label           string                     `json:"label"`
	TxID            string                     `json:"txid"`
	CreatedAt       types.MillisecondTimestamp `json:"created_at"`
	State           WithdrawState              `json:"state"`
	TransactionType TransactionType            `json:"transaction_type"`
}

type WithdrawalAddress struct {
	UUID            string                      `json:"uuid"`
	Currency        string                      `json:"currency"`
	NetworkProtocol string                      `json:"network_protocol"`
	Address         string                      `json:"address"`
	ExtraLabel      string                      `json:"extra_label"`
	CreatedAt       types.MillisecondTimestamp  `json:"created_at"`
	ActivatedAt     *types.MillisecondTimestamp `json:"activated_at"`
	IsInternal      bool                        `json:"is_internal"`
}
