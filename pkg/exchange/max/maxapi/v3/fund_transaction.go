package v3

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// FundTransactionState is the state of a fund transaction:
// processing, failed, canceled or done.
type FundTransactionState string

const (
	FundTransactionStateProcessing FundTransactionState = "processing"
	FundTransactionStateFailed     FundTransactionState = "failed"
	FundTransactionStateCanceled   FundTransactionState = "canceled"
	FundTransactionStateDone       FundTransactionState = "done"
)

// FundDeposit is a deposit from the fund transaction ledger, internal
// transfers included (unlike Deposit).
type FundDeposit struct {
	SN         string                     `json:"sn"`
	IsInternal bool                       `json:"is_internal"`
	Currency   string                     `json:"currency"`
	Amount     fixedpoint.Value           `json:"amount"`
	State      FundTransactionState       `json:"state"`
	CreatedAt  types.MillisecondTimestamp `json:"created_at"`

	// NetworkProtocol, ToAddress and TxID are empty for internal deposits.
	NetworkProtocol string `json:"network_protocol"`
	ToAddress       string `json:"to_address"`
	TxID            string `json:"txid"`

	// From is the sender's email, empty for external deposits.
	From string `json:"from"`
}

type FundReward struct {
	SN        string                     `json:"sn"`
	Currency  string                     `json:"currency"`
	Amount    fixedpoint.Value           `json:"amount"`
	State     FundTransactionState       `json:"state"`
	CreatedAt types.MillisecondTimestamp `json:"created_at"`
	Type      RewardType                 `json:"type"`
	Note      string                     `json:"note"`

	// ToSN is the serial number of the sub-account that received the reward.
	ToSN string `json:"to_sn"`
}

// FundTransferSource is one end of a FundTransfer.
type FundTransferSource struct {
	Platform   string     `json:"platform"`
	SN         string     `json:"sn"`
	WalletType WalletType `json:"wallet_type"`
}

type FundTransfer struct {
	SN        string                     `json:"sn"`
	Currency  string                     `json:"currency"`
	Amount    fixedpoint.Value           `json:"amount"`
	State     FundTransactionState       `json:"state"`
	CreatedAt types.MillisecondTimestamp `json:"created_at"`
	From      *FundTransferSource        `json:"from"`
	To        *FundTransferSource        `json:"to"`
}

type FundWithdrawal struct {
	SN         string                     `json:"sn"`
	IsInternal bool                       `json:"is_internal"`
	Currency   string                     `json:"currency"`
	Amount     fixedpoint.Value           `json:"amount"`
	State      FundTransactionState       `json:"state"`
	CreatedAt  types.MillisecondTimestamp `json:"created_at"`

	// NetworkProtocol, Fee, FeeCurrency, ToAddress and TxID are empty for internal withdrawals.
	NetworkProtocol string           `json:"network_protocol"`
	Fee             fixedpoint.Value `json:"fee"`
	FeeCurrency     string           `json:"fee_currency"`
	ToAddress       string           `json:"to_address"`
	Label           string           `json:"label"`
	TxID            string           `json:"txid"`

	// To is the receiver's email or address, empty for external withdrawals.
	To string `json:"to"`
}
