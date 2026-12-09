package okex

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

func TestConvertAdlRiskLevel(t *testing.T) {
	cases := []struct {
		adl   int
		level types.AdlRiskLevel
		ok    bool
	}{
		{0, "", false},
		{1, types.AdlRiskLevelLow, true},
		{2, types.AdlRiskLevelMiddle, true},
		{3, types.AdlRiskLevelMiddle, true},
		{4, types.AdlRiskLevelHigh, true},
		{5, types.AdlRiskLevelExtremelyHigh, true},
		{6, "", false},
	}
	for _, c := range cases {
		level, ok := convertAdlRiskLevel(fixedpoint.NewFromInt(int64(c.adl)))
		assert.Equal(t, c.ok, ok, "adl=%d", c.adl)
		assert.Equal(t, c.level, level, "adl=%d", c.adl)
	}
}

func newAdlTestExchange(t *testing.T, body string, check func(q map[string][]string)) *Exchange {
	ex := New("key", "secret", "passphrase")
	ex.IsFutures = true
	transport := &httptesting.MockTransport{}
	ex.client.HttpClient.Transport = transport
	transport.GET("/api/v5/account/positions", func(req *http.Request) (*http.Response, error) {
		if check != nil {
			check(req.URL.Query())
		}
		return httptesting.BuildResponseString(http.StatusOK, body), nil
	})
	return ex
}

func TestExchange_QueryFuturesAdlRisk(t *testing.T) {
	t.Run("empty positions", func(t *testing.T) {
		ex := newAdlTestExchange(t, `{"code":"0","data":[]}`, nil)
		risks, err := ex.QueryFuturesAdlRisk(context.Background(), "BTCUSDT")
		assert.NoError(t, err)
		assert.Empty(t, risks)
	})

	t.Run("all symbols, no instId sent", func(t *testing.T) {
		ex := newAdlTestExchange(t, `{"code":"0","data":[
			{"instId":"BTC-USDT-SWAP","adl":"1","uTime":"1700000000000"},
			{"instId":"ETH-USDT-SWAP","adl":"4","uTime":"1700000000000"},
			{"instId":"SOL-USDT-SWAP","adl":"","uTime":"1700000000000"}]}`,
			func(q map[string][]string) { assert.NotContains(t, q, "instId") })
		risks, err := ex.QueryFuturesAdlRisk(context.Background(), "")
		assert.NoError(t, err)
		assert.Len(t, risks, 2) // unknown adl skipped
		assert.Equal(t, types.AdlRiskLevelLow, risks["BTCUSDT"].RiskLevel)
		assert.Equal(t, types.AdlRiskLevelHigh, risks["ETHUSDT"].RiskLevel)
		assert.Equal(t, int64(1700000000000), risks["BTCUSDT"].UpdateTime.UnixMilli())
	})

	t.Run("hedge mode keeps worst level", func(t *testing.T) {
		ex := newAdlTestExchange(t, `{"code":"0","data":[
			{"instId":"BTC-USDT-SWAP","posSide":"long","adl":"5","uTime":"1700000000000"},
			{"instId":"BTC-USDT-SWAP","posSide":"short","adl":"2","uTime":"1700000000000"}]}`, nil)
		risks, err := ex.QueryFuturesAdlRisk(context.Background(), "BTCUSDT")
		assert.NoError(t, err)
		assert.Len(t, risks, 1)
		assert.Equal(t, types.AdlRiskLevelExtremelyHigh, risks["BTCUSDT"].RiskLevel)
	})

	t.Run("non-futures", func(t *testing.T) {
		ex := New("key", "secret", "passphrase")
		_, err := ex.QueryFuturesAdlRisk(context.Background(), "BTCUSDT")
		assert.Error(t, err)
	})
}
