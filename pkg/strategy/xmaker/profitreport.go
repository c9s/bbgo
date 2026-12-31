package xmaker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/report"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
)

const profitBackfillTimeout = 30 * time.Second

// ProfitReportConfig adds the PnL of the recent time windows to the profit stats notification
type ProfitReportConfig struct {
	// Windows are the rolling windows to report, e.g. [1h, 3h, 24h, 7d]
	Windows []types.Duration `json:"windows"`

	EquityCurve *EquityCurveConfig `json:"equityCurve,omitempty"`
}

func (c *ProfitReportConfig) Defaults() {
	if c.EquityCurve != nil {
		c.EquityCurve.Defaults()
	}
}

func (c *ProfitReportConfig) Validate() error {
	for _, w := range c.Windows {
		if w <= 0 {
			return fmt.Errorf("profitReport.windows must be positive, got %s", w.Duration())
		}
	}
	if c.EquityCurve != nil {
		return c.EquityCurve.Validate()
	}
	return nil
}

// initPnLHistory creates the PnL history and loads the profits of the previous runs.
// It must be called after the profit fixer, which rewrites the profit records, and
// before the trade collector starts, so that no profit is added twice.
func (s *Strategy) initPnLHistory(ctx context.Context) {
	if s.ProfitReport == nil || (len(s.ProfitReport.Windows) == 0 && s.ProfitReport.EquityCurve == nil) {
		return
	}

	s.pnlHistory = report.NewPnLHistory(report.DefaultPnLHistoryLimit, time.Now())

	ctx, cancel := context.WithTimeout(ctx, profitBackfillTimeout)
	defer cancel()

	// the position stamps these identifiers on every profit it makes
	profits, err := s.Environment.QueryLastProfits(ctx, service.ProfitQueryOptions{
		Strategy:           ID,
		StrategyInstanceID: s.InstanceID(),
		Symbol:             s.Position.Symbol,
	}, report.DefaultPnLHistoryLimit)
	if errors.Is(err, bbgo.ErrProfitServiceNotAvailable) {
		s.logger.Infof("no database for the profits, the pnl history starts from now")
		return
	} else if err != nil {
		s.logger.WithError(err).Warnf("unable to load the profits, the pnl history starts from now")
		return
	}

	s.pnlHistory.Backfill(profits)
	s.logger.Infof("loaded %d profits into the pnl history", len(profits))
}

func (s *Strategy) notifyProfitStats() {
	if s.pnlHistory == nil || len(s.ProfitReport.Windows) == 0 {
		bbgo.Notify(s.ProfitStats)
		return
	}

	bbgo.Notify(report.NewPnLReport(s.ProfitStats.ProfitStats, s.pnlHistory, s.ProfitReport.Windows, time.Now()))
}
