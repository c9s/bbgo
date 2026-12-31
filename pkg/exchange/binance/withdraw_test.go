package binance

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

func TestExchange_Withdraw(t *testing.T) {
	const (
		address = "rEb8TK3gBgk5auZkwc6sHnwrGVJH8DuaLh"
		asset   = "XRP"
	)

	for _, tc := range []struct {
		name           string
		options        *types.WithdrawalOptions
		network, tag   string
		hasNet, hasTag bool
	}{
		{name: "network and tag", options: &types.WithdrawalOptions{Network: asset, AddressTag: "12345"}, network: asset, tag: "12345", hasNet: true, hasTag: true},
		{name: "tag only", options: &types.WithdrawalOptions{AddressTag: "12345"}, tag: "12345", hasTag: true},
		{name: "network only", options: &types.WithdrawalOptions{Network: asset}, network: asset, hasNet: true},
		{name: "no options"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var params url.Values
			transport := &httptesting.MockTransport{}
			transport.POST("/sapi/v1/capital/withdraw/apply", func(req *http.Request) (*http.Response, error) {
				params = req.URL.Query()
				if req.Body != nil {
					if err := req.ParseForm(); err != nil {
						return nil, err
					}
					for k, v := range req.PostForm {
						params[k] = v
					}
				}
				return httptesting.BuildResponseString(http.StatusOK, `{"id":"7213fea8e94b4a5593d507237e5a555b"}`), nil
			})

			client := binanceapi.NewClient("")
			client.Auth("key", "secret", nil)
			client.HttpClient = &http.Client{Transport: transport}
			ex := &Exchange{client2: client}

			require.NoError(t, ex.Withdraw(context.Background(), asset, fixedpoint.NewFromInt(25), address, tc.options))

			assert.Equal(t, asset, params.Get("coin"))
			assert.Equal(t, address, params.Get("address"))
			assert.Equal(t, tc.network, params.Get("network"))
			assert.Equal(t, tc.tag, params.Get("addressTag"))
			assert.Equal(t, tc.hasNet, params.Has("network"))
			assert.Equal(t, tc.hasTag, params.Has("addressTag"))
		})
	}
}
