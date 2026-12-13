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
// when TEST_KRAKEN=1. The tests below only read account data.
func getTestClientOrSkip(t *testing.T) *RestClient {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}

	key, secret, ok := testutil.IntegrationTestConfigured(t, "KRAKEN")
	if !ok {
		t.Skip("Please configure all credentials about KRAKEN")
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
	t.Logf("balances: %+v", balances)

	openOrders, err := client.NewGetOpenOrdersRequest().Do(ctx)
	require.NoError(t, err)
	t.Logf("open orders: %+v", openOrders)

	trades, err := client.NewGetTradesHistoryRequest().Limit(5).WithCursor(true).Do(ctx)
	require.NoError(t, err)
	t.Logf("trades: %+v", trades)

	token, err := client.NewGetWebSocketsTokenRequest().Do(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, token.Token)
}
