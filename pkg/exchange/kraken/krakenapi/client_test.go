package krakenapi

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testutil"
)

// getTestClientOrSkip returns a client authenticated with KRAKEN_API_KEY / KRAKEN_API_SECRET,
// read from the environment or from .env.local, when TEST_KRAKEN=1. The tests below only read
// account data.
//
// The credentials are not logged, not even masked: a masked base64 secret still shows the
// pieces between its '/' and '+' characters.
func getTestClientOrSkip(t *testing.T) *RestClient {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}

	testutil.LoadDotEnv(t, ".env.local")

	key, secret := os.Getenv("KRAKEN_API_KEY"), os.Getenv("KRAKEN_API_SECRET")
	if os.Getenv("TEST_KRAKEN") != "1" || key == "" || secret == "" {
		t.Skip("set TEST_KRAKEN=1 and KRAKEN_API_KEY / KRAKEN_API_SECRET to run the private api tests")
		return nil
	}

	client := NewClient()
	require.NoError(t, client.Auth(key, secret))
	return client
}

func TestClient_Private(t *testing.T) {
	client := getTestClientOrSkip(t)
	ctx := context.Background()

	balances, err := client.NewGetBalanceExRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d balance entries", len(balances))

	openOrders, err := client.NewGetOpenOrdersRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d open orders", len(openOrders.Open))

	closedOrders, err := client.NewGetClosedOrdersRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("%d closed orders", len(closedOrders.Closed))

	trades, err := client.NewGetTradesHistoryRequest().Limit(5).WithCursor(true).Do(ctx)
	require.NoError(t, err)
	t.Logf("%d trades", len(trades.Trades))

	token, err := client.NewGetWebSocketsTokenRequest().Do(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, token.Token)
}
