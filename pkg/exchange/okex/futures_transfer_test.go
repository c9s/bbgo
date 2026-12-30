package okex

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

// countingTransport counts the requests and rejects them
type countingTransport struct{ requests int }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.requests++
	return nil, errors.New("unexpected request")
}

func TestExchange_TransferFuturesAccountAsset(t *testing.T) {
	ex := New("key", "secret", "passphrase")
	ex.IsFutures = true
	transport := &countingTransport{}
	ex.client.HttpClient.Transport = transport

	ctx := context.Background()
	assert.NoError(t, ex.TransferFuturesAccountAsset(ctx, "BTC", Number(1), types.TransferIn))
	assert.NoError(t, ex.TransferFuturesAccountAsset(ctx, "BTC", Number(1), types.TransferOut))
	assert.ErrorContains(t, ex.TransferFuturesAccountAsset(ctx, "BTC", Number(1), 0), "unexpected transfer direction")
	assert.Zero(t, transport.requests, "the transfer must not send any request")
}

func TestExchange_QueryAccountConfig(t *testing.T) {
	newExchange := func(body string) *Exchange {
		ex := New("key", "secret", "passphrase")
		transport := &httptesting.MockTransport{}
		ex.client.HttpClient.Transport = transport
		transport.GET("/api/v5/account/config", func(*http.Request) (*http.Response, error) {
			return httptesting.BuildResponseString(http.StatusOK, body), nil
		})
		return ex
	}

	config, err := newExchange(`{"code":"0","data":[{"uid":"447","acctLv":"3"}]}`).QueryAccountConfig(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "447", config.Uid)
	assert.Equal(t, int64(3), int64(config.AccountLevel))

	_, err = newExchange(`{"code":"0","data":[]}`).QueryAccountConfig(context.Background())
	assert.ErrorContains(t, err, "empty")
}

func TestExchange_QueryFuturesAccount_AvailableBalance(t *testing.T) {
	ex := New("key", "secret", "passphrase")
	ex.IsFutures = true
	transport := &httptesting.MockTransport{}
	ex.client.HttpClient.Transport = transport
	transport.GET("/api/v5/account/balance", func(*http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK,
			`{"code":"0","data":[{"totalEq":"1000","adjEq":"900","availEq":"650.5","imr":"","details":[]}]}`), nil
	})
	transport.GET("/api/v5/account/positions", func(*http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK, `{"code":"0","data":[]}`), nil
	})

	account, err := ex.QueryFuturesAccount(context.Background())
	require.NoError(t, err)
	assert.Equal(t, Number(650.5).String(), account.FuturesInfo.AvailableBalance.String())
}
