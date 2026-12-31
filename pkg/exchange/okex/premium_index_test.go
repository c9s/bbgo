package okex

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
)

const (
	testMarkPriceRow = `{"instId":"BTC-USDT-SWAP","instType":"SWAP","markPx":"51347.8","ts":"1798680643432"}`
	testUnknownInst  = `{"code":"51001","data":[],"msg":"Instrument ID doesn't exist."}`
)

// testFundingRateRow has a settled rate and a later funding time that differ from the upcoming ones on purpose
func testFundingRateRow(rate string) string {
	return fmt.Sprintf(`{"instId":"BTC-USDT-SWAP","instType":"SWAP","fundingRate":"%s","settFundingRate":"0.0009",`+
		`"nextFundingRate":"","fundingTime":"1798704000000","nextFundingTime":"1798732800000","ts":"1798680620725"}`, rate)
}

func okxData(rows string) string {
	return `{"code":"0","msg":"","data":[` + rows + `]}`
}

// newPremiumIndexTestExchange serves the given response bodies and records the queries by path
func newPremiumIndexTestExchange(fundingRateBody, markPriceBody string) (*Exchange, map[string]url.Values) {
	ex := New("key", "secret", "passphrase")
	ex.IsFutures = true

	queries := make(map[string]url.Values)
	transport := &httptesting.MockTransport{}
	ex.client.HttpClient.Transport = transport
	for path, body := range map[string]string{
		"/api/v5/public/funding-rate": fundingRateBody,
		"/api/v5/public/mark-price":   markPriceBody,
	} {
		transport.GET(path, func(req *http.Request) (*http.Response, error) {
			queries[req.URL.Path] = req.URL.Query()
			return httptesting.BuildResponseString(http.StatusOK, body), nil
		})
	}
	return ex, queries
}

//nolint:goconst // repeated literals keep the test cases readable
func TestExchange_QueryPremiumIndex(t *testing.T) {
	ctx := context.Background()

	t.Run("request and conversion", func(t *testing.T) {
		ex, queries := newPremiumIndexTestExchange(okxData(testFundingRateRow("0.0001")), okxData(testMarkPriceRow))
		index, err := ex.QueryPremiumIndex(ctx, "BTCUSDT")
		require.NoError(t, err)

		assert.Equal(t, map[string]url.Values{
			"/api/v5/public/funding-rate": {"instId": {testSwapInstID}},
			"/api/v5/public/mark-price":   {"instType": {"SWAP"}, "instId": {testSwapInstID}},
		}, queries)

		assert.Equal(t, "BTCUSDT", index.Symbol)
		assert.Equal(t, Number("51347.8").String(), index.MarkPrice.String())
		assert.Equal(t, Number("0.0001").String(), index.LastFundingRate.String())
		assert.Equal(t, int64(1798704000000), index.NextFundingTime.UnixMilli())
		assert.Equal(t, int64(1798680643432), index.Time.UnixMilli())
	})

	t.Run("negative funding rate", func(t *testing.T) {
		ex, _ := newPremiumIndexTestExchange(okxData(testFundingRateRow("-0.0002")), okxData(testMarkPriceRow))
		index, err := ex.QueryPremiumIndex(ctx, "BTCUSDT")
		require.NoError(t, err)
		assert.Equal(t, Number("-0.0002").String(), index.LastFundingRate.String())
	})

	fundingRate := okxData(testFundingRateRow("0.0001"))
	for _, tc := range []struct {
		name, fundingRate, markPrice, wantErr string
	}{
		{"funding rate api error", testUnknownInst, okxData(testMarkPriceRow), "51001"},
		{"funding rate empty", okxData(""), okxData(testMarkPriceRow), "unexpected funding rate response"},
		{"mark price api error", fundingRate, testUnknownInst, "51001"},
		{"mark price empty", fundingRate, okxData(""), "unexpected mark price response"},
		{"mark price without a value", fundingRate,
			okxData(`{"instId":"BTC-USDT-SWAP","instType":"SWAP","markPx":"","ts":"1798680643432"}`),
			"unexpected mark price response"},
		{"mark price of another instrument", fundingRate,
			okxData(`{"instId":"ETH-USDT-SWAP","instType":"SWAP","markPx":"3000","ts":"1798680643432"}`),
			"unexpected mark price response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, _ := newPremiumIndexTestExchange(tc.fundingRate, tc.markPrice)
			index, err := ex.QueryPremiumIndex(ctx, "BTCUSDT")
			assert.ErrorContains(t, err, tc.wantErr)
			assert.Nil(t, index)
		})
	}

	t.Run("non-futures exchange", func(t *testing.T) {
		ex, queries := newPremiumIndexTestExchange(fundingRate, okxData(testMarkPriceRow))
		ex.IsFutures = false
		_, err := ex.QueryPremiumIndex(ctx, "BTCUSDT")
		assert.Error(t, err)
		assert.Empty(t, queries)
	})
}
