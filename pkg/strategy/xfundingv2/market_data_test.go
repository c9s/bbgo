package xfundingv2

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/datasource/coinmarketcap"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

func Test_queryTopCapAssets(t *testing.T) {
	apiKey := os.Getenv("COINMARKETCAP_API_KEY")
	if apiKey == "" {
		t.Skip("COINMARKETCAP_API_KEY not set, skipping test")
	}
	strategy := &Strategy{
		MarketSelectionConfig: &MarketSelectionConfig{
			TopNCap: 10,
		},
		coinmarketcapClient: coinmarketcap.New(apiKey),
	}
	ctx := context.Background()
	topCapMarkets, err := strategy.queryTopCapAssets(ctx)

	assert.NoError(t, err)
	assert.NotEmpty(t, topCapMarkets)
}

// collateralRateJSON is a trimmed response of the Binance portfolio margin
// collateral-rate endpoint.
const collateralRateJSON = `{
	"code": "000000",
	"message": null,
	"data": [
		{"asset": "BTC", "collateralRate": "0.95", "updateTime": 1766046000000, "virtual": false, "discountFactor": "0.95"},
		{"asset": "ETH", "collateralRate": "0.95", "updateTime": 1766046000000, "virtual": false, "discountFactor": "0.95"},
		{"asset": "BNB", "collateralRate": "0.9", "updateTime": 1766046000000, "virtual": false, "discountFactor": "0.9"},
		{"asset": "DOGE", "collateralRate": "0.7", "updateTime": 1766046000000, "virtual": false, "discountFactor": "0.7"}
	],
	"success": true
}`

func Test_queryPortfolioModeCollateralRates(t *testing.T) {
	// queryPortfolioModeCollateralRates calls http.Get, so the default client is
	// the only seam: point it at a mock for the duration of the test. No test in
	// this package runs in parallel, so swapping the global is safe here.
	transport := &httptesting.MockTransport{}
	transport.GET("/bapi/margin/v1/public/margin/portfolio/collateral-rate", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK, collateralRateJSON), nil
	})

	original := http.DefaultClient.Transport
	http.DefaultClient.Transport = transport
	t.Cleanup(func() { http.DefaultClient.Transport = original })

	ctx := context.Background()
	symbols := []string{"BTC", "ETH", "BNB"}
	collateralRates, err := queryPortfolioModeCollateralRates(ctx, symbols)

	require.NoError(t, err)
	assert.Equal(t, map[string]fixedpoint.Value{
		"BTC": fixedpoint.MustNewFromString("0.95"),
		"ETH": fixedpoint.MustNewFromString("0.95"),
		"BNB": fixedpoint.MustNewFromString("0.9"),
	}, collateralRates, "only the requested assets are returned")
}
