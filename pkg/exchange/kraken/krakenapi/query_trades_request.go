package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

// QueryTradesRequest queries own trades by their trade txids. It adds 2 to the REST call
// counter.
//
//go:generate PostRequest -url "/0/private/QueryTrades" -type QueryTradesRequest -responseDataType .TradeMap
type QueryTradesRequest struct {
	client requestgen.AuthenticatedAPIClient

	// txID is a trade txid, or a comma delimited list of up to 20 trade txids.
	txID string `param:"txid,required"`
}

func (c *RestClient) NewQueryTradesRequest(txID string) *QueryTradesRequest {
	return &QueryTradesRequest{client: c, txID: txID}
}
