package v3

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

func TestMarket_UnmarshalJSON(t *testing.T) {
	// as GET /api/v3/markets returns it
	data := []byte(`{
		"id": "solusdt",
		"status": "active",
		"base_unit": "sol",
		"base_unit_precision": 3,
		"min_base_amount": 0.1,
		"quote_unit": "usdt",
		"quote_unit_precision": 2,
		"min_quote_amount": 8.0,
		"m_wallet_supported": false
	}`)

	var m Market
	assert.NoError(t, json.Unmarshal(data, &m))

	assert.Equal(t, "solusdt", m.ID)
	assert.Equal(t, "active", m.Status)
	assert.Equal(t, "sol", m.BaseUnit)
	assert.Equal(t, 3, m.BaseUnitPrecision)
	assert.Equal(t, fixedpoint.MustNewFromString("0.1"), m.MinBaseAmount)
	assert.Equal(t, "usdt", m.QuoteUnit)
	assert.Equal(t, fixedpoint.NewFromInt(8), m.MinQuoteAmount)
	assert.False(t, m.SupportMargin)
}
