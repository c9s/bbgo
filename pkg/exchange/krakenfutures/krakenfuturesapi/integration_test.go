package krakenfuturesapi

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testutil"
)

// getTestClientOrSkip returns a client authenticated with the Derivatives api key in
// KRAKENFUTURES_API_KEY / KRAKENFUTURES_API_SECRET (from the environment or .env.local), when
// TEST_KRAKENFUTURES=1. With KRAKENFUTURES_DEMO=1 it talks to demo-futures.kraken.com, whose
// self-service accounts need no funds. The credentials are never logged.
func getTestClientOrSkip(t *testing.T) *RestClient {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}

	testutil.LoadDotEnv(t, ".env.local")

	key, secret := os.Getenv("KRAKENFUTURES_API_KEY"), os.Getenv("KRAKENFUTURES_API_SECRET")
	if os.Getenv("TEST_KRAKENFUTURES") != "1" || key == "" || secret == "" {
		t.Skip("set TEST_KRAKENFUTURES=1 and KRAKENFUTURES_API_KEY / KRAKENFUTURES_API_SECRET to run the private api tests")
	}

	c := NewClient()
	if os.Getenv("KRAKENFUTURES_DEMO") == "1" {
		c = NewClientWithBaseURL(DemoRestBaseURL)
	}

	require.NoError(t, c.Auth(key, secret))
	return c
}

// TestClient_Private only reads the account.
func TestClient_Private(t *testing.T) {
	c := getTestClientOrSkip(t)
	ctx := context.Background()

	accounts, err := c.NewGetAccountsRequest().Do(ctx)
	require.NoError(t, err)
	if accounts.Accounts.Flex != nil {
		t.Logf("flex wallet: %d currencies, margin equity %s", len(accounts.Accounts.Flex.Currencies), accounts.Accounts.Flex.MarginEquity)
	}

	positions, err := c.NewGetOpenPositionsRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d open positions", len(positions.OpenPositions))

	orders, err := c.NewGetOpenOrdersRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d open orders", len(orders.OpenOrders))

	fills, err := c.NewGetFillsRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d fills", len(fills.Fills))

	leverage, err := c.NewGetLeveragePreferencesRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d leverage preferences", len(leverage.LeveragePreferences))

	executions, err := c.NewGetExecutionEventsRequest().Count(10).Do(ctx)
	require.NoError(t, err, "the history api signs its path as it is")
	t.Logf("%d executions", len(executions.Elements))

	status, err := c.NewGetOrdersStatusRequest().CliOrdIDs([]string{"bbgo-none"}).Do(ctx)
	require.NoError(t, err, "a POST signs its form body")
	assert.Empty(t, status.Orders)
}

// TestClient_Public needs no credentials; run it with TEST_KRAKENFUTURES_PUBLIC=1.
func TestClient_Public(t *testing.T) {
	if os.Getenv("TEST_KRAKENFUTURES_PUBLIC") != "1" {
		t.Skip("set TEST_KRAKENFUTURES_PUBLIC=1 to run the live public api test")
	}

	c := NewClient()
	ctx := context.Background()

	instruments, err := c.NewGetInstrumentsRequest().Do(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, instruments.Instruments)

	ticker, err := c.NewGetTickerRequest("PF_XBTUSD").Do(ctx)
	require.NoError(t, err)
	assert.Equal(t, "PF_XBTUSD", ticker.Ticker.Symbol)
	assert.True(t, ticker.Ticker.Bid.Compare(ticker.Ticker.Ask) < 0)

	book, err := c.NewGetOrderBookRequest("PF_XBTUSD").Do(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, book.OrderBook.Bids)

	candles, err := c.NewGetCandlesRequest(TickTypeTrade, "PF_XBTUSD", Resolution1m).Count(5).Do(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, candles.Candles)
}
