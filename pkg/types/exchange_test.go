package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func Test_exchangeName(t *testing.T) {
	assert.Equal(t, ExchangeMax.String(), "max")
	name, err := ValidExchangeName("binance")
	assert.Equal(t, name, ExchangeName("binance"))
	assert.NoError(t, err)
	_, err = ValidExchangeName("dummy")
	assert.Error(t, err)
	assert.True(t, ExchangeMax.IsValid())
	assert.NotContains(t, SupportedExchanges, ExchangeKrakenFutures)
	name, err = ValidExchangeName("krakenfutures")
	assert.Equal(t, ExchangeKrakenFutures, name)
	assert.NoError(t, err)

	var markets MarketMap
	err = json.Unmarshal([]byte(`{"BTCUSD":{"exchange":"krakenfutures","symbol":"BTCUSD"}}`), &markets)
	assert.NoError(t, err)
	assert.Equal(t, ExchangeKrakenFutures, markets["BTCUSD"].Exchange)
}
