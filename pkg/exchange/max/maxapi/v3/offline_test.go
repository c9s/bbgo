package v3

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

// The tests in this file cover endpoints that are not exercised against the
// staging site: the margin endpoints, and the withdrawals, which need a key
// with the withdrawal scope. They check the request each builds and that the
// documented response decodes.

type capturedRequest struct {
	method string
	path   string
	query  url.Values
	body   map[string]any
}

func newMockedClient(t *testing.T) (*Client, *httptesting.MockTransport) {
	transport := &httptesting.MockTransport{}
	client := NewClient()
	client.Auth("key", "secret")
	client.HttpClient = &http.Client{Transport: transport}
	return client, transport
}

func capture(t *testing.T, captured *capturedRequest, payload any) httptesting.RoundTripFunc {
	return func(req *http.Request) (*http.Response, error) {
		captured.method = req.Method
		captured.path = req.URL.Path
		captured.query = req.URL.Query()
		if req.Body != nil {
			data, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			if len(data) > 0 {
				require.NoError(t, json.Unmarshal(data, &captured.body))
			}
		}
		return httptesting.BuildResponseString(http.StatusOK, mustJSON(t, payload)), nil
	}
}

func mustJSON(t *testing.T, v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	data, err := json.Marshal(v)
	require.NoError(t, err)
	return string(data)
}

const withdrawalJSON = `{
  "uuid": "18022603540001",
  "currency": "twd",
  "network_protocol": "fiat",
  "amount": "100.0",
  "fee": "15.0",
  "fee_currency": "twd",
  "to_address": "1234567890",
  "label": "0123456",
  "txid": null,
  "created_at": 1521726960357,
  "state": "processing",
  "transaction_type": "external"
}`

func TestTWDWithdrawalRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	transport.POST("/api/v3/withdrawal/twd", capture(t, &got, withdrawalJSON))

	withdrawal, err := client.NewTWDWithdrawalRequest("100").Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, map[string]any{"amount": "100"}, got.body)
	assert.NotEmpty(t, got.query.Get("nonce"))

	assert.Equal(t, "18022603540001", withdrawal.UUID)
	assert.Equal(t, WithdrawStateProcessing, withdrawal.State)
	assert.Equal(t, fixedpoint.NewFromInt(100), withdrawal.Amount)
	assert.Equal(t, TransactionTypeExternal, withdrawal.TransactionType)
}

func TestGetWithdrawalRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	transport.GET("/api/v3/withdrawal", capture(t, &got, withdrawalJSON))

	withdrawal, err := client.NewGetWithdrawalRequest("18022603540001").Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "18022603540001", got.query.Get("uuid"))
	assert.Equal(t, "18022603540001", withdrawal.UUID)
}

func TestGetMarginIndexPricesRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	// captured from the production API
	transport.GET("/api/v3/wallet/m/index_prices", capture(t, &got,
		`{"btcusdt":"59773.73","ethusdt":"1663.57666666","usdttwd":"33.007"}`))

	prices, err := client.NewGetMarginIndexPricesRequest().Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, fixedpoint.MustNewFromString("59773.73"), prices["btcusdt"])
	assert.Equal(t, fixedpoint.MustNewFromString("33.007"), prices["usdttwd"])
}

func TestGetMarginHistoricalIndexPricesRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	// captured from the production API
	transport.GET("/api/v3/wallet/m/historical_index_prices", capture(t, &got,
		`[{"timestamp":1796181300000,"price":"59758.90333333"},{"timestamp":1796181360000,"price":"59675.24"}]`))

	start := time.UnixMilli(1796181300000)
	end := time.UnixMilli(1796181360000)
	prices, err := client.NewGetMarginHistoricalIndexPricesRequest("btcusdt", start, end).Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "btcusdt", got.query.Get("market"))
	assert.Equal(t, "1796181300000", got.query.Get("start_time"))
	assert.Equal(t, "1796181360000", got.query.Get("end_time"))

	require.Len(t, prices, 2)
	assert.Equal(t, start, prices[0].Timestamp.Time())
	assert.Equal(t, fixedpoint.MustNewFromString("59675.24"), prices[1].Price)
}

func TestGetMarginLiquidationRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	// the example from the v3 API documentation
	transport.GET("/api/v3/wallet/m/liquidation", capture(t, &got, `{
  "sn": "210407080800050666",
  "ad_ratio": "1.2",
  "expected_ad_ratio": "1.5",
  "created_at": 1521726960357,
  "state": "liquidated",
  "repayments": [
    {"currency": "eth", "amount": "0.15", "principal": "0.1", "interest": "0.05", "state": "confirmed"}
  ],
  "liquidations": [
    {
      "market": "ethusdt", "type": "buy", "price": "3200", "volume": "0.1",
      "fee": "0.001", "fee_currency": "eth",
      "repayment": {"currency": "eth", "amount": "0.15", "principal": "0.1", "interest": "0.05", "state": "confirmed"}
    }
  ]
}`))

	detail, err := client.NewGetMarginLiquidationRequest("210407080800050666").Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "210407080800050666", got.query.Get("sn"))

	assert.Equal(t, "210407080800050666", detail.SN)
	assert.Equal(t, LiquidationStateLiquidated, detail.State)
	assert.Equal(t, fixedpoint.MustNewFromString("1.2"), detail.AdRatio)
	require.Len(t, detail.Repayments, 1)
	assert.Equal(t, fixedpoint.MustNewFromString("0.05"), detail.Repayments[0].Interest)
	require.Len(t, detail.Liquidations, 1)
	assert.Equal(t, "ethusdt", detail.Liquidations[0].Market)
	require.NotNil(t, detail.Liquidations[0].Repayment)
	assert.Equal(t, "eth", detail.Liquidations[0].Repayment.Currency)
}

func TestGetMarginTransferHistoryRequest(t *testing.T) {
	client, transport := newMockedClient(t)
	var got capturedRequest
	// the example from the v3 API documentation
	transport.GET("/api/v3/wallet/m/transfers", capture(t, &got, `[
  {"sn": "18022603540001", "side": "in", "currency": "usdt", "amount": "100.5", "created_at": 1521726960357, "state": "done"}
]`))

	transfers, err := client.NewGetMarginTransferHistoryRequest("usdt", MarginTransferSideIn).
		Order("asc").
		Limit(10).
		Do(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "usdt", got.query.Get("currency"))
	assert.Equal(t, "in", got.query.Get("side"))
	assert.Equal(t, "asc", got.query.Get("order"))
	assert.Equal(t, "10", got.query.Get("limit"))

	require.Len(t, transfers, 1)
	assert.Equal(t, MarginTransferSideIn, transfers[0].Side)
	assert.Equal(t, fixedpoint.MustNewFromString("100.5"), transfers[0].Amount)
}

func TestHistoryRequest_RejectsInvalidOrder(t *testing.T) {
	client, _ := newMockedClient(t)
	_, err := client.NewGetConvertHistoryRequest().Order("newest").Do(context.Background())
	assert.ErrorContains(t, err, "order")
}

func TestDepositAddress_EmptyWhileGenerating(t *testing.T) {
	var address DepositAddress
	require.NoError(t, json.Unmarshal([]byte(`{"currency":"usdt","network_protocol":"tron-trc20","currency_version":"trc20usdt","address":null}`), &address))
	assert.Nil(t, address.Address)
}

func TestCurrency_EmptyMinBorrowAmount(t *testing.T) {
	// captured from the production API: TWD is not borrowable and has no minimum
	var currency Currency
	require.NoError(t, json.Unmarshal([]byte(`{"currency":"twd","type":"fiat","precision":0,"m_wallet_supported":true,"m_wallet_mortgageable":true,"m_wallet_borrowable":false,"min_borrow_amount":"","networks":[{"token_contract_address":null,"precision":0,"id":"twd","network_protocol":"fiat","network_congested":false,"deposit_confirmations":0,"withdrawal_fee":30,"min_withdrawal_amount":100.0,"withdrawal_enabled":true,"deposit_enabled":true,"need_memo":false}],"staking":null}`), &currency))
	assert.True(t, currency.MinBorrowAmount.IsZero())
	require.Len(t, currency.Networks, 1)
	assert.Nil(t, currency.Networks[0].TokenContractAddress)
	assert.Equal(t, fixedpoint.NewFromInt(30), currency.Networks[0].WithdrawalFee)
	assert.Nil(t, currency.Staking)
}
