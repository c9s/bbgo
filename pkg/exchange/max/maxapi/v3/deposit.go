package v3

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type DepositState string

const (
	DepositStateProcessing DepositState = "processing"
	DepositStateFailed     DepositState = "failed"
	DepositStateCanceled   DepositState = "canceled"
	DepositStateDone       DepositState = "done"
)

type Deposit struct {
	UUID            string                     `json:"uuid"`
	Currency        string                     `json:"currency"`
	NetworkProtocol string                     `json:"network_protocol"`
	Amount          fixedpoint.Value           `json:"amount"`
	Address         string                     `json:"to_address"`
	TxID            string                     `json:"txid"`
	CreatedAt       types.MillisecondTimestamp `json:"created_at"`
	Confirmations   int64                      `json:"confirmations"`
	State           DepositState               `json:"state"`
	StateReason     string                     `json:"state_reason"`
}

// DepositAddress is the deposit address of a currency version.
type DepositAddress struct {
	Currency        string `json:"currency"`
	NetworkProtocol string `json:"network_protocol"`
	CurrencyVersion string `json:"currency_version"`

	// Address is empty while it is being generated or when deposits are
	// suspended; request it again later.
	Address *string `json:"address"`
}
