package max

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/max/maxapi"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

func TestStream_MarketTrade(t *testing.T) {
	stream := NewStream(New("", "", ""))

	var trades []types.Trade
	stream.OnMarketTrade(func(trade types.Trade) { trades = append(trades, trade) })
	// the private trades have their own callback
	stream.OnTradeUpdate(func(trade types.Trade) { t.Errorf("unexpected private trade: %v", trade) })

	dispatch := func(payload string) {
		e, err := maxapi.ParseMessage([]byte(payload))
		require.NoError(t, err)
		stream.dispatchEvent(e)
	}

	// trades from before the subscription
	dispatch(`{"c":"trade","M":"usdttwd","e":"snapshot","t":[{"p":"33.04","v":"12.41","T":1798542243976,"tr":"up","rpi":false}],"T":1798542243999}`)
	assert.Empty(t, trades)

	// the entry with an unknown trend is skipped, the others are not
	dispatch(`{"c":"trade","M":"usdttwd","e":"update","t":[` +
		`{"p":"33.04","v":"50","T":1798543972412,"tr":"UP","rpi":false},` +
		`{"p":"33.04","v":"1","T":1798543972412,"tr":"","rpi":false},` +
		`{"p":"33.039","v":"100","T":1798543972413,"tr":"down","rpi":false}],"T":1798543972426}`)

	require.Len(t, trades, 2)
	for i, want := range []struct {
		side                 types.SideType
		price, volume, quote float64
		time                 int64
	}{
		{types.SideTypeBuy, 33.04, 50, 1652, 1798543972412},
		{types.SideTypeSell, 33.039, 100, 3303.9, 1798543972413},
	} {
		got := trades[i]
		assert.Equal(t, types.ExchangeMax, got.Exchange)
		assert.Equal(t, "USDTTWD", got.Symbol)
		assert.Equal(t, want.side, got.Side)
		assert.Equal(t, want.side == types.SideTypeBuy, got.IsBuyer)
		assert.Equal(t, Number(want.price), got.Price)
		assert.Equal(t, Number(want.volume), got.Quantity)
		assert.Equal(t, Number(want.quote), got.QuoteQuantity)
		assert.Equal(t, want.time, got.Time.UnixMilli())
	}
}

func TestToGlobalMarketTrade_Invalid(t *testing.T) {
	for _, entry := range []maxapi.TradeEntry{
		{Trend: "sideways", Price: "1", Volume: "1"},
		{Trend: "up", Price: "abc", Volume: "1"},
		{Trend: "up", Price: "1", Volume: "abc"},
	} {
		_, err := toGlobalMarketTrade("btctwd", entry)
		assert.Error(t, err, "%+v", entry)
	}
}
