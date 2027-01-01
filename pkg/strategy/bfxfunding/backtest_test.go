package bfxfunding

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

var btStart = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

func borrow(after time.Duration, amount, rate float64, period int) rawTrade {
	return rawTrade{
		time: btStart.Add(after).UnixMilli(), volume: int64(amount * volumeScale),
		tick: int32(rate*rateScale + 0.5), period: uint8(period), taken: true, //nolint:gosec // at most 120
	}
}

func newBacktestStrategy(t *testing.T, backtest *BacktestConfig) *Strategy {
	backtest.StartTime = types.LooseFormatTime(btStart)
	backtest.OutputDir = t.TempDir()
	s := &Strategy{Currency: testSymbol, Amount: fixedpoint.NewFromInt(1000), Backtest: backtest}

	// the high rate tier is too small to be placed, so that only the channel offer is left
	s.HighRate.MaxRatio = 0.0001
	require.NoError(t, s.Defaults())
	require.NoError(t, s.Validate())
	return s
}

func (s *Strategy) testSimulate(raws []rawTrade, length time.Duration, holdDays int) (*simulation, *tradeHistory) {
	h := newTradeHistory(raws)
	end := btStart.Add(length)
	return s.simulate(h, s.analyzeHistory(h, btStart, end, day), end, day, holdDays), h
}

func TestSimulate(t *testing.T) {
	// the only trade before the start puts the channel offer at 0.0002 for 7 days
	history := borrow(-time.Hour, 100, 0.0002, 7)

	t.Run("fill and interest", func(t *testing.T) {
		s := newBacktestStrategy(t, &BacktestConfig{FillShare: 0.5})
		sim, h := s.testSimulate([]rawTrade{history, borrow(12*time.Hour, 5000, 0.0002, 7)}, 10*day, 0)

		require.Len(t, sim.Loans, 1)
		loan := sim.Loans[0]
		assert.InDelta(t, 1000, loan.Amount, 1e-6)
		assert.Equal(t, 0.0002, loan.Rate)
		assert.Equal(t, btStart.Add(12*time.Hour), loan.Start)
		assert.Equal(t, loan.Start.Add(7*day), loan.End)

		// 1000 * 0.0002 * 7 days = 1.4, 15% of it is the fee
		r := s.newBacktestReport(h, btStart, btStart.Add(10*day), []*simulation{sim})
		sc := r.Scenarios[0]
		assert.InDelta(t, 1.4*0.85, sc.NetInterest, 1e-9)
		assert.InDelta(t, 1.4*0.15, sc.Fee, 1e-9)
		assert.InDelta(t, 0.7, sc.Utilization, 1e-9)
		assert.InDelta(t, 0.0002*365, sc.LentAPR, 1e-9)
		assert.InDelta(t, 0.7*0.0002*365*0.85, sc.NetAPR, 1e-9)
		assert.InDelta(t, 7, sc.AvgLoanDays, 1e-9)
		assert.InDelta(t, 12, sc.AvgFillHours, 1e-9)
		require.Len(t, sc.Daily, 10)
		assert.InDelta(t, 0.5, sc.Daily[0].Utilization, 1e-9)
		assert.InDelta(t, 1, sc.Daily[1].Utilization, 1e-9)
		assert.InDelta(t, 0, sc.Daily[8].Utilization, 1e-9)
	})

	t.Run("only the share of the volume fills", func(t *testing.T) {
		s := newBacktestStrategy(t, &BacktestConfig{FillShare: 0.1})
		sim, _ := s.testSimulate([]rawTrade{history, borrow(12*time.Hour, 5000, 0.0002, 7)}, 5*day, 0)
		require.Len(t, sim.Loans, 1)
		assert.InDelta(t, 500, sim.Loans[0].Amount, 1e-6)
	})

	t.Run("trades that do not reach the offer", func(t *testing.T) {
		lender := borrow(time.Minute, 1e6, 0.0002, 7)
		lender.taken = false
		s := newBacktestStrategy(t, &BacktestConfig{FillShare: 1})
		sim, _ := s.testSimulate([]rawTrade{
			history,
			lender,
			borrow(2*time.Minute, 10, 0.00019, 7), // a lower rate
			borrow(3*time.Minute, 10, 0.0002, 2),  // another period
		}, 14*time.Minute, 0)
		assert.Empty(t, sim.Loans)
	})

	t.Run("a higher rate fills at the rate of the offer", func(t *testing.T) {
		s := newBacktestStrategy(t, &BacktestConfig{FillShare: 1})
		sim, _ := s.testSimulate([]rawTrade{history, borrow(time.Minute, 1e4, 0.0005, 7)}, day, 0)
		require.Len(t, sim.Loans, 1)
		assert.Equal(t, 0.0002, sim.Loans[0].Rate)
	})

	t.Run("returned early and lent again", func(t *testing.T) {
		s := newBacktestStrategy(t, &BacktestConfig{FillShare: 1})
		raws := []rawTrade{history}
		for i := 0; i < 10*24; i++ {
			raws = append(raws, borrow(time.Duration(i)*time.Hour+time.Minute, 1e4, 0.0002, 7))
		}

		sim, _ := s.testSimulate(raws, 9*day, 2)
		require.Greater(t, len(sim.Loans), 3)
		for i, l := range sim.Loans {
			assert.Equal(t, 2*day, l.End.Sub(l.Start))
			if i > 0 {
				assert.False(t, l.Start.Before(sim.Loans[i-1].End), "the capital is never lent twice")
			}
		}
	})

	t.Run("no look-ahead", func(t *testing.T) {
		s := newBacktestStrategy(t, &BacktestConfig{FillShare: 1})
		h := newTradeHistory([]rawTrade{history, borrow(20*time.Minute, 1e6, 0.001, 30)})
		steps := s.analyzeHistory(h, btStart, btStart.Add(time.Hour), day)
		require.Len(t, steps, 4)
		assert.Equal(t, 0.0002, steps[1].channel.Upper)
		assert.Equal(t, 0.001, steps[2].channel.Upper)
	})
}

func TestBacktestReport_write(t *testing.T) {
	s := newBacktestStrategy(t, &BacktestConfig{HoldDays: []int{2, 0}})
	raws := []rawTrade{borrow(-time.Hour, 100, 0.0002, 7), borrow(time.Hour, 1e6, 0.0002, 7)}
	sim, h := s.testSimulate(raws, 40*day, 2)
	full, _ := s.testSimulate(raws, 40*day, 0)
	r := s.newBacktestReport(h, btStart, btStart.Add(40*day), []*simulation{sim, full})
	require.Len(t, r.Scenarios[0].Months, 2)
	assert.Equal(t, "2026-04", r.Scenarios[0].Months[1].Date)
	assert.InDelta(t, 9, r.Scenarios[0].Months[1].Days, 1e-9)

	path, err := r.write(s.Backtest.OutputDir)
	require.NoError(t, err)

	html, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(html), `"currency":"fUST"`)

	data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "summary.json"))
	require.NoError(t, err)
	assert.True(t, json.Valid(data))
	assert.FileExists(t, filepath.Join(filepath.Dir(path), "daily.csv"))
	assert.FileExists(t, filepath.Join(filepath.Dir(path), "loans.csv"))
}

func TestBacktestConfig(t *testing.T) {
	var s Strategy
	require.NoError(t, json.Unmarshal([]byte(`{
		"currency": "fUST", "amount": 1000, "channel": {"window": "168h"},
		"backtest": {"startTime": "2026-01-01", "endTime": "2026-02-01"}
	}`), &s))
	require.NoError(t, s.Defaults())
	require.NoError(t, s.Validate())
	assert.Equal(t, []types.Duration{types.Duration(7 * day)}, s.Backtest.ChannelWindows)
	assert.Equal(t, 0.15, s.Backtest.FeeRate)

	s.Amount = fixedpoint.Zero
	assert.ErrorContains(t, s.Validate(), "amount is required")
}

func TestSimulate_lentCountsInHighRateTier(t *testing.T) {
	s := newBacktestStrategy(t, &BacktestConfig{FillShare: 1})
	s.HighRate.MaxRatio = 0.4

	var raws []rawTrade
	for d := -1; d < 4; d++ {
		for _, tr := range []rawTrade{
			borrow(time.Duration(d)*day+23*time.Hour, 1e6, 0.0002, 2),
			borrow(time.Duration(d)*day+23*time.Hour, 60000, 0.001, 120),
		} {
			tr.taken = false
			raws = append(raws, tr)
		}

		if d == 0 || d == 3 {
			raws = append(raws, borrow(time.Duration(d)*day+23*time.Hour+time.Minute, 1000, 0.001, 120))
		}

		if d == 0 {
			// returned on the day 2, before the second high rate borrower comes
			raws = append(raws, borrow(23*time.Hour+2*time.Minute, 600, 0.0002, 2))
		}
	}

	sim, _ := s.testSimulate(raws, 5*day, 0)
	amounts := map[Tier]float64{}
	for _, l := range sim.Loans {
		amounts[l.Tier] += l.Amount
	}

	assert.InDelta(t, 400, amounts[TierHighRate], 1e-6)
	assert.InDelta(t, 600, amounts[TierChannel], 1e-6)
}
