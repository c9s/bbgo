package kucoinapi

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

func TestParseKLines(t *testing.T) {
	// the first element is the start time, the prices are in the order of
	// open, close, high, low, and are followed by the volume and the quote volume.
	klines, err := parseKLines([]byte(`[
		["1545904980","0.058","0.049","0.059","0.048","0.018","0.000945"],
		["1545904920","0.058","0.072","0.073","0.057","0.103","0.006986"]
	]`), "BTC-USDT", "1min")
	require.NoError(t, err)
	assert.Equal(t, []KLine{
		{
			Symbol: "BTC-USDT", Interval: "1min", StartTime: types.NewMillisecondTimestampFromInt(1545904980000),
			Open: testhelper.Number("0.058"), Close: testhelper.Number("0.049"), High: testhelper.Number("0.059"), Low: testhelper.Number("0.048"),
			Volume: testhelper.Number("0.018"), QuoteVolume: testhelper.Number("0.000945"),
		},
		{
			Symbol: "BTC-USDT", Interval: "1min", StartTime: types.NewMillisecondTimestampFromInt(1545904920000),
			Open: testhelper.Number("0.058"), Close: testhelper.Number("0.072"), High: testhelper.Number("0.073"), Low: testhelper.Number("0.057"),
			Volume: testhelper.Number("0.103"), QuoteVolume: testhelper.Number("0.006986"),
		},
	}, klines)
}

// testdata/candles.json is a response of the public endpoint GET /api/v1/market/candles
func TestParseKLines_Recorded(t *testing.T) {
	data, err := os.ReadFile("testdata/candles.json")
	require.NoError(t, err)

	var response struct {
		Data json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(data, &response))

	klines, err := parseKLines(response.Data, "BTC-USDT", "1min")
	require.NoError(t, err)
	require.Len(t, klines, 20)

	for i, k := range klines {
		assert.True(t, k.Low.Sign() > 0)
		assert.True(t, k.High.Compare(k.Open) >= 0 && k.High.Compare(k.Close) >= 0)
		assert.True(t, k.Low.Compare(k.Open) <= 0 && k.Low.Compare(k.Close) <= 0)
		assert.True(t, k.QuoteVolume.Compare(k.Volume) > 0)
		if i > 0 {
			// from the newest to the oldest
			assert.Equal(t, time.Minute, klines[i-1].StartTime.Time().Sub(k.StartTime.Time()))
		}
	}
}

func TestParseKLines_Empty(t *testing.T) {
	for _, input := range []string{`[]`, `null`} {
		klines, err := parseKLines([]byte(input), "BTC-USDT", "1min")
		assert.NoError(t, err, input)
		assert.Empty(t, klines, input)
	}
}

func TestParseKLines_Invalid(t *testing.T) {
	for _, input := range []string{
		``,
		`{}`,
		`[["1545904980"`,
		`[["1545904980","0.058","0.049","0.059","0.048","0.018"]]`,
		`[[]]`,
		`[null]`,
		`[["abc","0.058","0.049","0.059","0.048","0.018","0.000945"]]`,
		`[["1545904980","abc","0.049","0.059","0.048","0.018","0.000945"]]`,
		`[["1545904980","0.058","0.049","0.059","0.048","0.018","abc"]]`,
	} {
		_, err := parseKLines([]byte(input), "BTC-USDT", "1min")
		assert.Error(t, err, input)
	}
}
