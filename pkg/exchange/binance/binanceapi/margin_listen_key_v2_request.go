package binanceapi

import (
	"bytes"
	"encoding/json"

	"github.com/c9s/requestgen"
)

// Margin user data stream listen key V2.
// Accounts whose margin user data stream has been migrated by Binance reject
// POST /sapi/v1/userListenToken with error code -3086 and must use these endpoints.
//
// A listen key is valid for 1 hour, and each keepalive (PUT) extends it by 1 hour.
// After a close (DELETE), the stream receives an eventStreamTerminated event.

type CreateMarginListenKeyV2Response struct {
	ListenKey string `json:"listenKey"`
}

// MarginListenKeyV2EmptyResponse accepts the empty (or "{}") body returned by
// the keepalive and close endpoints; the default JSON decoding fails on an empty body.
type MarginListenKeyV2EmptyResponse struct{}

func (r *MarginListenKeyV2EmptyResponse) Unmarshal(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil
	}

	var v any
	return json.Unmarshal(data, &v)
}

//go:generate requestgen -method POST -url "/sapi/v2/margin/listen-key" -type CreateMarginListenKeyV2Request -responseType .CreateMarginListenKeyV2Response
type CreateMarginListenKeyV2Request struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewCreateMarginListenKeyV2Request() *CreateMarginListenKeyV2Request {
	return &CreateMarginListenKeyV2Request{client: c}
}

//go:generate requestgen -method PUT -url "/sapi/v2/margin/listen-key" -type KeepaliveMarginListenKeyV2Request -responseType .MarginListenKeyV2EmptyResponse
type KeepaliveMarginListenKeyV2Request struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewKeepaliveMarginListenKeyV2Request() *KeepaliveMarginListenKeyV2Request {
	return &KeepaliveMarginListenKeyV2Request{client: c}
}

//go:generate requestgen -method DELETE -url "/sapi/v2/margin/listen-key" -type CloseMarginListenKeyV2Request -responseType .MarginListenKeyV2EmptyResponse
type CloseMarginListenKeyV2Request struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewCloseMarginListenKeyV2Request() *CloseMarginListenKeyV2Request {
	return &CloseMarginListenKeyV2Request{client: c}
}
