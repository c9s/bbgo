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
