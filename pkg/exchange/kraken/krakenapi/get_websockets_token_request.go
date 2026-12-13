package krakenapi

import (
	"github.com/c9s/requestgen"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

type WebSocketsToken struct {
	Token string `json:"token"`

	// Expires is the token lifetime in seconds.
	Expires int64 `json:"expires"`
}

// GetWebSocketsTokenRequest mints the token that authenticates the private WebSocket
// connection. It needs the "Access WebSocket API" permission on the api key.
//
//go:generate PostRequest -url "/0/private/GetWebSocketsToken" -type GetWebSocketsTokenRequest -responseDataType .WebSocketsToken
type GetWebSocketsTokenRequest struct {
	client requestgen.AuthenticatedAPIClient
}

func (c *RestClient) NewGetWebSocketsTokenRequest() *GetWebSocketsTokenRequest {
	return &GetWebSocketsTokenRequest{client: c}
}
