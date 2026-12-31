package okex

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

// testFundingInfoRow is a funding rate row whose upcoming settlement is at 1798704000000
func testFundingInfoRow(instType, instID, nextFundingTime string) string {
	return fmt.Sprintf(`{"instId":"%s","instType":"%s","fundingRate":"0.0001","nextFundingRate":"",`+
		`"maxFundingRate":"0.00375","minFundingRate":"-0.0025",`+
		`"fundingTime":"1798704000000","nextFundingTime":"%s","ts":"1798680620725"}`, instID, instType, nextFundingTime)
}

func newFundingInfoTestExchange(body string) (*Exchange, *[]url.Values) {
	ex := New("key", "secret", "passphrase")
	ex.IsFutures = true

	var queries []url.Values
	transport := &httptesting.MockTransport{}
	ex.client.HttpClient.Transport = transport
	transport.GET("/api/v5/public/funding-rate", func(req *http.Request) (*http.Response, error) {
		queries = append(queries, req.URL.Query())
		return httptesting.BuildResponseString(http.StatusOK, body), nil
	})
	return ex, &queries
}

//nolint:goconst // repeated literals keep the test cases readable
func TestExchange_QueryFuturesFundingInfo(t *testing.T) {
	ctx := context.Background()
	validRow := testFundingInfoRow("SWAP", testSwapInstID, "1798732800000")

	t.Run("request and conversion", func(t *testing.T) {
		ex, queries := newFundingInfoTestExchange(okxData(strings.Join([]string{
			validRow,
			testFundingInfoRow("SWAP", "ETH-USDT-SWAP", "1798718400000"),
			testFundingInfoRow("SWAP", "H100-USDT-SWAP", "1798707600000"),
			testFundingInfoRow("FUTURES", "SOL-USDT-310404", "1798732800000"),
		}, ",")))
		infos, err := ex.QueryFuturesFundingInfo(ctx)
		require.NoError(t, err)
		assert.Equal(t, []url.Values{{"instId": {"ANY"}}}, *queries)

		// the X-Perps row is filtered out
		require.Len(t, infos, 3)
		assert.Equal(t, types.ExchangeOKEx, infos[0].Exchange)
		assert.Equal(t, "BTCUSDT", infos[0].Symbol)
		assert.Equal(t, Number("0.00375").String(), infos[0].FundingRateCap.String())
		assert.Equal(t, Number("-0.0025").String(), infos[0].FundingRateFloor.String())
		assert.Equal(t, 8, infos[0].FundingIntervalHours)
		assert.Equal(t, int64(1798680620725), infos[0].UpdateTime.UnixMilli())

		assert.Equal(t, "ETHUSDT", infos[1].Symbol)
		assert.Equal(t, 4, infos[1].FundingIntervalHours)
		assert.Equal(t, "H100USDT", infos[2].Symbol)
		assert.Equal(t, 1, infos[2].FundingIntervalHours)
	})

	for name, nextFundingTime := range map[string]string{
		"missing next funding time": "",
		"zero interval":             "1798704000000",
		"negative interval":         "1798700400000",
		"90 minutes interval":       "1798709400000",
	} {
		t.Run(name, func(t *testing.T) {
			invalidRow := testFundingInfoRow("SWAP", "ETH-USDT-SWAP", nextFundingTime)

			ex, _ := newFundingInfoTestExchange(okxData(invalidRow + "," + validRow))
			infos, err := ex.QueryFuturesFundingInfo(ctx)
			require.NoError(t, err)
			require.Len(t, infos, 1)
			assert.Equal(t, "BTCUSDT", infos[0].Symbol)

			ex, _ = newFundingInfoTestExchange(okxData(invalidRow))
			_, err = ex.QueryFuturesFundingInfo(ctx)
			assert.ErrorContains(t, err, "no swap funding info")
		})
	}

	t.Run("api error", func(t *testing.T) {
		ex, _ := newFundingInfoTestExchange(testUnknownInst)
		_, err := ex.QueryFuturesFundingInfo(ctx)
		assert.ErrorContains(t, err, "51001")
	})

	t.Run("empty response", func(t *testing.T) {
		ex, _ := newFundingInfoTestExchange(okxData(""))
		_, err := ex.QueryFuturesFundingInfo(ctx)
		assert.ErrorContains(t, err, "no swap funding info")
	})

	t.Run("non-futures exchange", func(t *testing.T) {
		ex, queries := newFundingInfoTestExchange(okxData(validRow))
		ex.IsFutures = false
		_, err := ex.QueryFuturesFundingInfo(ctx)
		assert.Error(t, err)
		assert.Empty(t, *queries)
	})
}
