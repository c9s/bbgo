package v3

//go:generate -command GetRequest requestgen -method GET
//go:generate -command PostRequest requestgen -method POST
//go:generate -command DeleteRequest requestgen -method DELETE

import (
	"github.com/c9s/requestgen"
)

// GetSubAccountRequest queries one sub-account by its sn. It is only
// allowed for the main account: sent with X-Sub-Account it fails with 2069.
//
//go:generate GetRequest -url "/api/v3/sub_account" -type GetSubAccountRequest -responseType .SubAccount
type GetSubAccountRequest struct {
	client requestgen.AuthenticatedAPIClient

	sn string `param:"sn,required"`
}

func (s *SubAccountService) NewGetSubAccountRequest(sn string) *GetSubAccountRequest {
	return &GetSubAccountRequest{client: s.Client, sn: sn}
}
