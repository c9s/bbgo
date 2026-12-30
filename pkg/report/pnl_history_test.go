package report

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const testSymbol = "BTCUSDT"

var testNow = time.Date(2026, 1, 2, 12, 30, 0, 0, time.UTC)

func testProfit(at time.Time, profit float64) *types.Profit {
	return &types.Profit{
		Symbol:    testSymbol,
		TradedAt:  at,
		Profit:    fixedpoint.NewFromFloat(profit),
		NetProfit: fixedpoint.NewFromFloat(profit - 0.5),
	}
}

func ago(d time.Duration) time.Time {
	return testNow.Add(-d)
}

func TestPnLHistory_Summary(t *testing.T) {
	h := NewPnLHistory(0, time.Time{})
	assert.Equal(t, DefaultPnLHistoryLimit, h.Limit())

	h.Add(nil)
	h.Add(testProfit(ago(30*time.Minute), 10))
	h.Add(testProfit(ago(5*time.Hour), 7))
	// a recovered trade arrives late, but it belongs to the time it was traded
	h.Add(testProfit(ago(2*time.Hour), -4))
	require.Equal(t, 3, h.Len())

	s := h.Summary(ago(time.Hour), time.Time{})
	assert.Equal(t, 1, s.Count)
	assert.Equal(t, 10.0, s.Profit.Float64())
	assert.Equal(t, 9.5, s.NetProfit.Float64())

	s = h.Summary(ago(3*time.Hour), time.Time{})
	assert.Equal(t, 2, s.Count)
	assert.Equal(t, 6.0, s.Profit.Float64())
	assert.Equal(t, 5.0, s.NetProfit.Float64())
	assert.Equal(t, 10.0, s.GrossProfit.Float64())
	assert.Equal(t, -4.0, s.GrossLoss.Float64())

	// the start is inclusive and the end is exclusive
	s = h.Summary(ago(5*time.Hour), ago(2*time.Hour))
	assert.Equal(t, 1, s.Count)
	assert.Equal(t, 7.0, s.Profit.Float64())

	// the exchange clock is ahead of ours
	h.Add(testProfit(testNow.Add(time.Second), 1))
	assert.Equal(t, 2, h.Summary(ago(time.Hour), time.Time{}).Count)
	assert.Equal(t, 1, h.Summary(ago(time.Hour), testNow).Count)

	assert.Equal(t, 0, h.Summary(testNow, ago(time.Hour)).Count)
}

func TestPnLHistory_Buckets(t *testing.T) {
	h := NewPnLHistory(0, time.Time{})
	assert.Empty(t, h.Buckets(time.Hour, time.Time{}, testNow))

	h.Add(testProfit(time.Date(2026, 1, 2, 9, 59, 59, 0, time.UTC), 1))
	h.Add(testProfit(time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC), 2))
	h.Add(testProfit(time.Date(2026, 1, 2, 12, 10, 0, 0, time.UTC), 4))

	var starts []int
	var profits []float64
	for _, b := range h.Buckets(time.Hour, time.Time{}, testNow) {
		assert.Equal(t, time.Hour, b.EndTime.Sub(b.StartTime))
		starts = append(starts, b.StartTime.Hour())
		profits = append(profits, b.Profit.Float64())
	}
	assert.Equal(t, []int{9, 10, 11, 12}, starts)
	assert.Equal(t, []float64{1, 2, 0, 4}, profits)

	// the same records in another time frame
	buckets := h.Buckets(2*time.Hour, ago(3*time.Hour), testNow)
	require.Len(t, buckets, 3)
	assert.Equal(t, 8, buckets[0].StartTime.Hour())
	assert.Equal(t, 1.0, buckets[0].Profit.Float64())
	assert.Equal(t, 2.0, buckets[1].Profit.Float64())
	assert.Equal(t, 4.0, buckets[2].Profit.Float64())

	assert.Empty(t, h.Buckets(0, ago(time.Hour), testNow))
	assert.Empty(t, h.Buckets(time.Hour, testNow, ago(time.Hour)))
}

func TestPnLHistory_Limit(t *testing.T) {
	h := NewPnLHistory(2, time.Time{})
	h.Add(testProfit(ago(3*time.Hour), 1))
	h.Add(testProfit(ago(2*time.Hour), 2))
	assert.True(t, h.Since().IsZero())

	h.Add(testProfit(ago(1*time.Hour), 4))
	assert.Equal(t, 2, h.Len())
	assert.Equal(t, 6.0, h.Summary(time.Time{}, time.Time{}).Profit.Float64())
	assert.Equal(t, ago(2*time.Hour), h.Since())
}

func TestPnLHistory_Backfill(t *testing.T) {
	// the newest first, as the database returns them
	profits := []types.Profit{
		*testProfit(ago(2*time.Hour), 2),
		*testProfit(ago(4*time.Hour), 1),
	}

	t.Run("complete", func(t *testing.T) {
		h := NewPnLHistory(10, testNow)
		assert.Equal(t, testNow, h.Since())

		h.Add(testProfit(testNow, 4))
		h.Backfill(profits)
		assert.Equal(t, 3, h.Len())
		assert.True(t, h.Since().IsZero())
		assert.Equal(t, 6.0, h.Summary(ago(3*time.Hour), time.Time{}).Profit.Float64())
	})

	t.Run("reached the limit", func(t *testing.T) {
		h := NewPnLHistory(2, testNow)
		h.Backfill(profits)
		assert.Equal(t, ago(4*time.Hour), h.Since())
	})

	t.Run("no profits", func(t *testing.T) {
		h := NewPnLHistory(2, testNow)
		h.Backfill(nil)
		assert.True(t, h.Since().IsZero())
	})
}
