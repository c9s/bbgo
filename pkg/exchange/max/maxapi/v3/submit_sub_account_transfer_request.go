package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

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

	// toSN is the sub-account to transfer to, for a transfer from the main account.
	toSN *string `param:"to_sn"`

	// toMain transfers back to the main account; send it from the
	// sub-account, with the client's SetSubAccount.
	toMain *bool `param:"to_main"`
}

func (s *SubAccountService) NewSubmitSubAccountTransferRequest() *SubmitSubAccountTransferRequest {
	return &SubmitSubAccountTransferRequest{client: s.Client}
}
