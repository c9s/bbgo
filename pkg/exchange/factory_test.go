package exchange

import (
	"testing"

	"github.com/c9s/bbgo/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestFubonPublicFactory(t *testing.T) {
	t.Setenv("FUBON_SIDECAR_SOCKET", "")
	ex, err := NewPublic(types.ExchangeFubon)
	require.NoError(t, err)
	require.Equal(t, types.ExchangeFubon, ex.Name())
	require.True(t, types.ExchangeFubon.IsValid())
	_, supported := types.SupportedExchanges[types.ExchangeFubon]
	require.False(t, supported)
	options, err := factories[types.ExchangeFubon].EnvLoader("FUBON")
	require.NoError(t, err)
	require.Empty(t, options[OptionKeySidecarSocket])
}

func TestBullishFactory(t *testing.T) {
	ex, err := NewPublic(types.ExchangeBullish)
	require.NoError(t, err)
	require.Equal(t, types.ExchangeBullish, ex.Name())
	require.True(t, types.ExchangeBullish.IsValid())
	_, supported := types.SupportedExchanges[types.ExchangeBullish]
	require.False(t, supported, "no kline table for the backtest sessions")

	t.Setenv("BULLISH_API_KEY", "key")
	t.Setenv("BULLISH_API_SECRET", "secret")
	t.Setenv("BULLISH_TRADING_ACCOUNT_ID", "111000000000001")
	t.Setenv("BULLISH_DEMO", "1")
	options, err := factories[types.ExchangeBullish].EnvLoader("BULLISH")
	require.NoError(t, err)
	require.Equal(t, "111000000000001", options[OptionKeyTradingAccountID])
	require.Equal(t, "1", options[OptionKeyDemo])

	ex2, err := NewWithEnvVarPrefix(types.ExchangeBullish, "")
	require.NoError(t, err)
	require.Equal(t, types.ExchangeBullish, ex2.Name())
}
