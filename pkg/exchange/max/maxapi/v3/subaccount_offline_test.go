package v3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

func TestGetSubAccountRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	// captured from the staging site
	transport.GET("/api/v3/sub_account", capture(t, &got,
		`{"sn":"s19-6dikjo","name":"40722169-1903-4d14-8479-f852998746b5","created_at":1756730007991}`))

	subAccount, err := client.SubAccountService.NewGetSubAccountRequest("s19-6dikjo").Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "s19-6dikjo", got.query.Get("sn"))
	assert.Equal(t, "s19-6dikjo", subAccount.SN)
	assert.Equal(t, time.UnixMilli(1756730007991), subAccount.CreatedAt.Time())
}

func TestSubAccountTransfer_CreatedAtUnits(t *testing.T) {
	// The transfer response has sent created_at in seconds, while the other
	// sub-account responses use milliseconds. Both must decode to the same time.
	const transfer = `{"sn":"250901123914870616917","currency":"usdt","amount":"10.0","state":"processing","created_at":%s,"from_sub_account":{"sn":"main"},"to_sub_account":{"sn":"iui1xt"}}`

	for unit, createdAt := range map[string]string{
		"seconds":      "1756730358",
		"milliseconds": "1756730358000",
	} {
		t.Run(unit, func(t *testing.T) {
			var tr SubAccountTransfer
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(transfer, createdAt)), &tr))
			assert.Equal(t, time.Unix(1756730358, 0), tr.CreatedAt.Time())
			assert.Equal(t, fixedpoint.NewFromInt(10), tr.Amount)
			assert.Equal(t, MainAccountSN, tr.FromSubAccount.SN)
			assert.Equal(t, "iui1xt", tr.ToSubAccount.SN)
		})
	}
}

func TestSubmitSubAccountTransferRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	transport.POST("/api/v3/sub_account/transfer", capture(t, &got,
		`{"sn":"250901123914870616917","currency":"usdt","amount":"10.0","state":"processing","created_at":1756730358,"from_sub_account":{"sn":"main"},"to_sub_account":{"sn":"iui1xt"}}`))

	_, err := client.SubAccountService.NewSubmitSubAccountTransferRequest().
		Currency("usdt").
		Amount("10").
		ToSN("iui1xt").
		Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "usdt", got.body["currency"])
	assert.Equal(t, "10", got.body["amount"])
	assert.Equal(t, "iui1xt", got.body["to_sn"])
	assert.NotContains(t, got.body, "to_main")
}

func TestSubmitSubAccountTransferRequest_RequiresToSN(t *testing.T) {
	client, _ := newMockedClient(t)
	_, err := client.SubAccountService.NewSubmitSubAccountTransferRequest().
		Currency("usdt").
		Amount("10").
		Do(context.Background())
	assert.ErrorContains(t, err, "to_sn is required")
}

func TestIsSubAccountNotAllowed(t *testing.T) {
	client, transport := newMockedClient(t)
	client.SetSubAccount("s19-6dikjo")
	// captured from the staging site, for GET /api/v3/sub_accounts with X-Sub-Account
	transport.GET("/api/v3/sub_accounts", func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, "s19-6dikjo", req.Header.Get("X-Sub-Account"))
		return httptesting.SetHeader(
			httptesting.BuildResponseString(http.StatusUnauthorized,
				`{"success":false,"error":{"code":2069,"message":"The sub account is not allowed."}}`),
			"Content-Type", "application/json; charset=utf-8"), nil
	})

	_, err := client.SubAccountService.NewGetSubAccountsRequest().Do(context.Background())
	require.Error(t, err)

	code, ok := ErrorCode(err)
	assert.True(t, ok)
	assert.Equal(t, ErrCodeSubAccountNotAllowed, code)
	assert.True(t, IsSubAccountNotAllowed(err))

	assert.False(t, IsSubAccountNotAllowed(errors.New("2069")))
	_, ok = ErrorCode(nil)
	assert.False(t, ok)
}
