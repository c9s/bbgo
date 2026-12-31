package bfxfunding

import (
	"math/rand"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/service/bfxservice"
	"github.com/c9s/bbgo/pkg/types"
)

// TestRollingWindow checks that the rolling analysis gives the same result as the live one in every step
func TestRollingWindow(t *testing.T) {
	r := rand.New(rand.NewSource(1)) //nolint:gosec // reproducible test data
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	periods := []int{2, 2, 2, 7, 30, 120}

	var raws []rawTrade
	var trades []FundingTrade
	now := start
	for i := 0; i < 5000; i++ {
		now = now.Add(time.Duration(r.Intn(120)) * time.Second)
		st := bfxservice.FundingTrade{
			ID:   int64(i),
			Time: types.Time(now),
			// the ticks are coarse, so that many trades share a rate
			Rate:   fixedpoint.NewFromInt(int64(20 + r.Intn(300))).Div(fixedpoint.NewFromInt(1000000)),
			Amount: fixedpoint.NewFromInt(int64(1 + r.Intn(100000))).Neg(),
			Period: periods[r.Intn(len(periods))],
		}
		raws = append(raws, toRawTrade(st))
		trades = append(trades, toFundingTrade(st))
	}

	s := &Strategy{}
	require.NoError(t, s.Defaults())

	h := newTradeHistory(raws)
	lookback, window := 48*time.Hour, 6*time.Hour
	zoneWindow, channelWindow := newRollingWindow(h, lookback), newRollingWindow(h, window)
	steps := 0
	for at := start.Add(time.Hour); at.Before(now); at = at.Add(15 * time.Minute) {
		zoneWindow.advance(at)
		channelWindow.advance(at)

		wantZone, err := AnalyzeHighRateZone(trades, at, lookback, s.HighRate)
		require.NoError(t, err)
		zone, err := zoneWindow.highRateZone(at, s.HighRate)
		require.NoError(t, err)

		wantChannel, err := AnalyzeRateChannel(trades, at, window, s.Channel)
		require.NoError(t, err)
		channel, err := channelWindow.rateChannel(s.Channel)
		require.NoError(t, err)

		require.InDelta(t, wantZone.Floor, zone.Floor, 1e-12)
		require.InDelta(t, wantZone.Ceil, zone.Ceil, 1e-12)
		require.InEpsilon(t, wantZone.DailyVolume, zone.DailyVolume, 1e-9)
		require.Equal(t, wantZone.Period, zone.Period)
		require.Equal(t, wantZone.Trades, zone.Trades)
		require.Len(t, zone.Levels, len(wantZone.Levels))
		for i, l := range wantZone.Levels {
			require.InDelta(t, l.Rate, zone.Levels[i].Rate, 1e-12)
			require.InDelta(t, l.Weight, zone.Levels[i].Weight, 1e-9)
		}

		require.InDelta(t, wantChannel.Lower, channel.Lower, 1e-12)
		require.InDelta(t, wantChannel.Mid, channel.Mid, 1e-12)
		require.InDelta(t, wantChannel.Upper, channel.Upper, 1e-12)
		require.Equal(t, wantChannel.Period, channel.Period)
		require.Equal(t, wantChannel.Trades, channel.Trades)
		steps++
	}

	assert.Greater(t, steps, 200)
}

func TestRollingWindow_Empty(t *testing.T) {
	w := newRollingWindow(newTradeHistory(nil), time.Hour)
	w.advance(time.Now())
	_, err := w.rateChannel(ChannelConfig{})
	assert.ErrorIs(t, err, errNoTrades)
	_, err = w.highRateZone(time.Now(), HighRateConfig{})
	assert.ErrorIs(t, err, errNoTrades)
}
