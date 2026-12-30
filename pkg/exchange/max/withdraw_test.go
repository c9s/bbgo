package max

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

func Test_chainName(t *testing.T) {
	for _, names := range [][]string{
		{"tron-trc20", "TRC20", "TRX", "tron", "TRON"},
		{"ethereum-erc20", "ethereum", "ERC20", "eth"},
		{"bsc-bep20", "bsc", "BSC", "BEP20"},
		{"polygon-erc20", "MATIC", "Polygon"},
		{"arbitrum-erc20", "ARBITRUM"},
		{"Avalanche C-Chain-erc20", "Avalanche C-Chain", "AVAXC"},
		{"solana-spl", "SOL"},
	} {
		for _, name := range names {
			assert.Equal(t, chainName(names[0]), chainName(name), name)
		}
	}

	// the token standard alone does not make two networks the same
	assert.NotEqual(t, chainName("ERC20"), chainName("polygon-erc20"))
	assert.NotEqual(t, chainName("ERC20"), chainName("arbitrum-erc20"))
}

func TestExchange_Withdraw(t *testing.T) {
	const addresses = `[
		{"uuid":"polygon-uuid","currency":"usdt","network_protocol":"polygon-erc20","address":"0xabc","is_internal":false},
		{"uuid":"eth-uuid","currency":"usdt","network_protocol":"ethereum-erc20","address":"0xabc","is_internal":false},
		{"uuid":"tron-uuid","currency":"usdt","network_protocol":"tron-trc20","address":"Txyz","is_internal":false},
		{"uuid":"internal-uuid","currency":"usdt","network_protocol":"","address":"foo@example.com","is_internal":true}
	]`

	for _, tc := range []struct {
		name     string
		address  string
		options  *types.WithdrawalOptions
		uuid     string // empty if the withdrawal must not be sent
		errorMsg string
	}{
		{name: "network selects the entry", address: "0xabc", options: &types.WithdrawalOptions{Network: "ERC20"}, uuid: "eth-uuid"},
		{name: "network protocol", address: "0xabc", options: &types.WithdrawalOptions{Network: "polygon-erc20"}, uuid: "polygon-uuid"},
		{name: "network not whitelisted", address: "0xabc", options: &types.WithdrawalOptions{Network: "BSC"}, errorMsg: "not in the whitelist of network BSC, only in: polygon-erc20, ethereum-erc20"},
		{name: "ambiguous without options", address: "0xabc", errorMsg: "the network is required"},
		{name: "ambiguous without network", address: "0xabc", options: &types.WithdrawalOptions{}, errorMsg: "the network is required"},
		{name: "single entry without network", address: "Txyz", uuid: "tron-uuid"},
		{name: "single entry with wrong network", address: "Txyz", options: &types.WithdrawalOptions{Network: "ETH"}, errorMsg: "not in the whitelist of network ETH"},
		{name: "internal address has no network", address: "foo@example.com", options: &types.WithdrawalOptions{Network: "TRC20"}, uuid: "internal-uuid"},
		{name: "unknown address", address: "0xdef", options: &types.WithdrawalOptions{Network: "ETH"}, errorMsg: "is not in the whitelist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []map[string]any
			transport := &httptesting.MockTransport{}
			transport.GET("/api/v3/withdraw_addresses", func(req *http.Request) (*http.Response, error) {
				return httptesting.BuildResponseString(http.StatusOK, addresses), nil
			})
			transport.POST("/api/v3/withdrawal", func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				var params map[string]any
				if err := json.Unmarshal(body, &params); err != nil {
					return nil, err
				}
				sent = append(sent, params)
				return httptesting.BuildResponseString(http.StatusOK, `{"uuid":"18022603540001","currency":"usdt","state":"processing"}`), nil
			})

			ex := New("key", "secret", "")
			ex.v3client.HttpClient = &http.Client{Transport: transport}

			err := ex.Withdraw(context.Background(), "USDT", fixedpoint.NewFromInt(100), tc.address, tc.options)
			if tc.uuid == "" {
				assert.ErrorContains(t, err, tc.errorMsg)
				assert.Empty(t, sent)
				return
			}

			require.NoError(t, err)
			require.Len(t, sent, 1)
			assert.Equal(t, tc.uuid, sent[0]["withdraw_address_uuid"])
			assert.Equal(t, "usdt", sent[0]["currency"])
		})
	}
}
