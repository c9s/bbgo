package types

import (
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// FuturesIncomeType is the category of a futures account income record.
// The values follow the Binance futures income types, so the Binance adapter maps them by a plain cast.
// Other exchanges map their own bill types onto these values.
type FuturesIncomeType string

const (
	FuturesIncomeTransfer         FuturesIncomeType = "TRANSFER"
	FuturesIncomeWelcomeBonus     FuturesIncomeType = "WELCOME_BONUS"
	FuturesIncomeFundingFee       FuturesIncomeType = "FUNDING_FEE"
	FuturesIncomeRealizedPnL      FuturesIncomeType = "REALIZED_PNL"
	FuturesIncomeCommission       FuturesIncomeType = "COMMISSION"
	FuturesIncomeReferralKickback FuturesIncomeType = "REFERRAL_KICKBACK"
	FuturesIncomeCommissionRebate FuturesIncomeType = "COMMISSION_REBATE"
	FuturesIncomeApiRebate        FuturesIncomeType = "API_REBATE"
	FuturesIncomeContestReward    FuturesIncomeType = "CONTEST_REWARD"
)

// FuturesIncome is one balance-changing event on a futures account.
//
// Source mapping:
//   - Binance /fapi/v1/income: income -> Income, tranId -> TxnID, time -> Time, info -> Info
//   - OKX /api/v5/account/bills-archive: pnl -> Income, billId -> TxnID, ts -> Time, ccy -> Asset, notes -> Info
//     (funding fee bills are type 8 with subType 173 expense / 174 income; OKX documents pnl as the
//     funding payment, while balChg only covers the account level balance)
type FuturesIncome struct {
	Exchange ExchangeName `json:"exchange"`

	// Symbol is the exchange-normalized symbol, e.g. BTCUSDT
	Symbol     string            `json:"symbol"`
	IncomeType FuturesIncomeType `json:"incomeType"`

	// Income is the signed balance change, positive means the account received the amount
	Income fixedpoint.Value `json:"income"`
	Asset  string           `json:"asset"`
	Info   string           `json:"info"`
	Time   time.Time        `json:"time"`

	// TxnID is the exchange transaction id of the record
	TxnID   int64  `json:"txnId"`
	TradeID string `json:"tradeId"`
}
