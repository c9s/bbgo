package xmaker

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

// testSymbol is not defined in the dnum build
const profitReportSymbol = "BTCUSDT"

func newProfitReportStrategy(environ *bbgo.Environment) *Strategy {
	s := &Strategy{
		Symbol:      profitReportSymbol,
		Environment: environ,
		Position:    types.NewPositionFromMarket(Market(profitReportSymbol)),
		logger:      logrus.New(),
	}
	s.Position.Strategy = ID
	s.Position.StrategyInstanceID = s.InstanceID()
	s.ProfitReport = &ProfitReportConfig{Windows: []types.Duration{types.Duration(time.Hour)}}
	return s
}

func TestProfitReportConfig(t *testing.T) {
	var config StrategyConfig
	require.NoError(t, json.Unmarshal([]byte(`{"profitReport": {"windows": ["1h", "90m", "7d"]}}`), &config))
	assert.Equal(t, []types.Duration{
		types.Duration(time.Hour), types.Duration(90 * time.Minute), types.Duration(7 * 24 * time.Hour),
	}, config.ProfitReport.Windows)
	assert.NoError(t, config.ProfitReport.Validate())

	config.ProfitReport.Windows = []types.Duration{0}
	assert.Error(t, config.ProfitReport.Validate())
}

func TestStrategy_initPnLHistory(t *testing.T) {
	ctx := context.Background()

	t.Run("not configured", func(t *testing.T) {
		s := newProfitReportStrategy(bbgo.NewEnvironment())
		s.ProfitReport = nil
		s.initPnLHistory(ctx)
		assert.Nil(t, s.pnlHistory)
	})

	t.Run("without database", func(t *testing.T) {
		s := newProfitReportStrategy(bbgo.NewEnvironment())
		s.initPnLHistory(ctx)
		require.NotNil(t, s.pnlHistory)
		assert.Equal(t, 0, s.pnlHistory.Len())
		assert.False(t, s.pnlHistory.Since().IsZero())
	})

	t.Run("restores the profits recorded by the previous run", func(t *testing.T) {
		environ := bbgo.NewEnvironment()
		require.NoError(t, environ.ConfigureDatabaseDriver(ctx, "sqlite3", filepath.Join(t.TempDir(), "test.sqlite3")))
		defer func() { _ = environ.DatabaseService.Close() }()

		prev := newProfitReportStrategy(environ)
		now := time.Now()
		for i, side := range []types.SideType{types.SideTypeBuy, types.SideTypeSell} {
			trade := types.Trade{
				ID:            uint64(i + 1),
				Exchange:      types.ExchangeMax,
				Symbol:        profitReportSymbol,
				Side:          side,
				Price:         Number(100 + 10*i),
				Quantity:      Number(1),
				QuoteQuantity: Number(100 + 10*i),
				Time:          types.Time(now.Add(time.Duration(i-2) * time.Minute)),
			}

			profit, netProfit, madeProfit := prev.Position.AddTrade(trade)
			if madeProfit {
				p := prev.Position.NewProfit(trade, profit, netProfit)
				environ.RecordPosition(prev.Position, trade, &p) //nolint:contextcheck // RecordPosition does not take a context
			}
		}

		s := newProfitReportStrategy(environ)
		s.initPnLHistory(ctx)
		require.Equal(t, 1, s.pnlHistory.Len())
		assert.True(t, s.pnlHistory.Since().IsZero())

		summary := s.pnlHistory.Summary(now.Add(-time.Hour), time.Time{})
		assert.Equal(t, fixedpoint.NewFromInt(10).Float64(), summary.Profit.Float64())
	})
}
