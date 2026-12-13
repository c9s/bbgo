package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

// QueryOrdersRequest queries orders, open or closed, by their order ids.
//
//go:generate PostRequest -url "/0/private/QueryOrders" -type QueryOrdersRequest -responseDataType .OrderMap
type QueryOrdersRequest struct {
	client requestgen.AuthenticatedAPIClient

	// txID is an order id, or a comma delimited list of up to 50 order ids.
	txID string `param:"txid,required"`

	trades *bool `param:"trades"`
}

func (c *RestClient) NewQueryOrdersRequest(txID string) *QueryOrdersRequest {
	return &QueryOrdersRequest{client: c, txID: txID}
}
