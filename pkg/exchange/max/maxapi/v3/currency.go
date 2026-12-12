package v3

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// CurrencyNetwork is one network (currency version) a currency can be
// deposited and withdrawn on.
type CurrencyNetwork struct {
	// ID is the currency version, e.g. "trc20usdt"; pass it to GetDepositAddressRequest.
	ID                   string           `json:"id"`
	TokenContractAddress *string          `json:"token_contract_address"`
	Precision            int              `json:"precision"`
	NetworkProtocol      string           `json:"network_protocol"`
	NetworkCongested     bool             `json:"network_congested"`
	DepositConfirmations int              `json:"deposit_confirmations"`
	WithdrawalFee        fixedpoint.Value `json:"withdrawal_fee"`
	MinWithdrawalAmount  fixedpoint.Value `json:"min_withdrawal_amount"`
	WithdrawalEnabled    bool             `json:"withdrawal_enabled"`
	DepositEnabled       bool             `json:"deposit_enabled"`
	NeedMemo             bool             `json:"need_memo"`
}

type CurrencyStaking struct {
	StakeFlag   bool `json:"stake_flag"`
	UnstakeFlag bool `json:"unstake_flag"`
}

type Currency struct {
	Currency            string            `json:"currency"`
	Type                string            `json:"type"` // fiat or crypto
	Precision           int               `json:"precision"`
	MWalletSupported    bool              `json:"m_wallet_supported"`
	MWalletMortgageable bool              `json:"m_wallet_mortgageable"`
	MWalletBorrowable   bool              `json:"m_wallet_borrowable"`
	MinBorrowAmount     fixedpoint.Value  `json:"min_borrow_amount"`
	Networks            []CurrencyNetwork `json:"networks"`
	Staking             *CurrencyStaking  `json:"staking"`
}
