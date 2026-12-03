package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// MainAccountSN is the sn of the main account, as a transfer target and in
// the transfer responses.
const MainAccountSN = "main"

// SubAccountRef names the account on one side of a sub-account transfer.
// The main account has an sn of its own, which shows up here as well.
type SubAccountRef struct {
	SN string `json:"sn"`
}

// SubAccountTransfer is the response of a sub-account transfer.
type SubAccountTransfer struct {
	Sn       string           `json:"sn"`
	Currency string           `json:"currency"`
	Amount   fixedpoint.Value `json:"amount"`
	State    string           `json:"state"`

	// CreatedAt has been sent in seconds while the other sub-account
	// responses use milliseconds; MillisecondTimestamp accepts both, telling
	// them apart by the number of digits.
	CreatedAt types.MillisecondTimestamp `json:"created_at"`

	FromSubAccount SubAccountRef `json:"from_sub_account"`
	ToSubAccount   SubAccountRef `json:"to_sub_account"`
}

//go:generate PostRequest -url "/api/v3/sub_account/transfer" -type SubmitSubAccountTransferRequest -responseType .SubAccountTransfer
type SubmitSubAccountTransferRequest struct {
	client requestgen.AuthenticatedAPIClient

	currency string `param:"currency,required"`

	amount string `param:"amount,required"`

	// toSN is the account to transfer to: a sub-account sn, or
	// MainAccountSN to transfer back from the sub-account the client is
	// set to with SetSubAccount.
	toSN string `param:"to_sn,required"`

	// toMain is no longer accepted by MAX, which answers "to_sn is
	// missing" without to_sn. It is kept so that callers still compile;
	// use ToSN(MainAccountSN) instead.
	toMain *bool `param:"to_main"`
}

func (s *SubAccountService) NewSubmitSubAccountTransferRequest() *SubmitSubAccountTransferRequest {
	return &SubmitSubAccountTransferRequest{client: s.Client}
}
