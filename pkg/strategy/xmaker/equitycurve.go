package xmaker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/report"
	"github.com/c9s/bbgo/pkg/style"
	"github.com/c9s/bbgo/pkg/types"
)

const unrealizedSampleInterval = time.Minute

// EquityCurveConfig posts a chart of the equity periodically
type EquityCurveConfig struct {
	// Mode is realized, equity (initial fund + realized) or total (initial fund + realized + unrealized)
	Mode report.EquityCurveMode `json:"mode"`

	// Window is the time range of the chart
	Window types.Duration `json:"window"`

	// PostInterval is how often the chart is posted. It is skipped when there is no new profit.
	PostInterval types.Duration `json:"postInterval"`
}

func (c *EquityCurveConfig) Defaults() {
	if c.Mode == "" {
		c.Mode = report.EquityCurveModeTotal
	}
	if c.Window == 0 {
		c.Window = types.Duration(24 * time.Hour)
	}
	if c.PostInterval == 0 {
		c.PostInterval = types.Duration(4 * time.Hour)
	}
}

func (c *EquityCurveConfig) Validate() error {
	if err := c.Mode.Validate(); err != nil {
		return err
	}
	if c.Window <= 0 {
		return fmt.Errorf("equityCurve.window must be positive, got %s", c.Window.Duration())
	}
	if c.PostInterval.Duration() < time.Minute {
		return fmt.Errorf("equityCurve.postInterval must be at least 1m, got %s", c.PostInterval.Duration())
	}
	return nil
}

// initEquityCurve must be called after initPnLHistory and before the streams are
// connected, so that no trade changes the balances and the profits in between.
func (s *Strategy) initEquityCurve(ctx context.Context) {
	if s.ProfitReport == nil || s.ProfitReport.EquityCurve == nil {
		return
	}

	s.captureInitialFund(ctx)

	startEquity := fixedpoint.Zero
	if s.InitialFund != nil {
		startEquity = s.InitialFund.Equity(s.ProfitStats.AccumulatedNetProfit)
	}
	s.equityCurve = report.NewEquityCurve(s.pnlHistory, startEquity)
}

// captureInitialFund stores the quote balance of the first run into the persistence
func (s *Strategy) captureInitialFund(ctx context.Context) {
	currency := s.makerMarket.QuoteCurrency
	if s.InitialFund != nil && s.InitialFund.Currency == currency {
		s.logger.Infof("using the initial fund captured at %s: %s %s", s.InitialFund.Time, s.InitialFund.Amount, currency)
		return
	}

	s.InitialFund = nil

	amount := sumNetBalance(s.tradingSessions(), currency)
	if amount.Sign() <= 0 {
		s.logger.Warnf("the net %s balance is %s, can not use it as the initial fund", currency, amount)
		return
	}

	s.InitialFund = &report.InitialFund{
		Currency:             currency,
		Amount:               amount,
		Time:                 time.Now(),
		AccumulatedNetProfit: s.ProfitStats.AccumulatedNetProfit,
	}

	// save it now, the shutdown may not be graceful
	bbgo.Sync(ctx, s)
	s.logger.Infof("captured the initial fund: %s %s", amount, currency)
}

// tradingSessions returns every session the strategy trades on, without duplicates
func (s *Strategy) tradingSessions() []*bbgo.ExchangeSession {
	sessions := []*bbgo.ExchangeSession{s.makerSession}
	if !slices.Contains(sessions, s.hedgeSession) {
		sessions = append(sessions, s.hedgeSession)
	}

	for _, m := range s.enabledHedgeMarkets() {
		if !slices.Contains(sessions, m.session) {
			sessions = append(sessions, m.session)
		}
	}
	return sessions
}

func sumNetBalance(sessions []*bbgo.ExchangeSession, currency string) fixedpoint.Value {
	sum := fixedpoint.Zero
	for _, session := range sessions {
		if account := session.GetAccount(); account != nil {
			if balance, ok := account.Balance(currency); ok {
				sum = sum.Add(balance.Net())
			}
		}
	}
	return sum
}

// equityCurveWorker samples the unrealized profit and posts the chart. It has its
// own goroutine because uploading a file blocks.
func (s *Strategy) equityCurveWorker(ctx context.Context) {
	defer s.logger.Info("equity curve worker exited")

	s.wg.Add(1)
	defer s.wg.Done()

	sampleTicker := time.NewTicker(unrealizedSampleInterval)
	defer sampleTicker.Stop()

	postTicker := time.NewTicker(s.ProfitReport.EquityCurve.PostInterval.Duration())
	defer postTicker.Stop()

	lastPostTime := time.Now()
	for {
		select {
		case <-ctx.Done():
			return

		case <-sampleTicker.C:
			s.sampleUnrealizedProfit(time.Now())

		case <-postTicker.C:
			now := time.Now()
			if s.pnlHistory.Summary(lastPostTime, time.Time{}).Count == 0 {
				continue
			}

			file, err := s.drawEquityCurve(now)
			if errors.Is(err, report.ErrNotEnoughPoints) {
				continue
			} else if err != nil {
				s.logger.WithError(err).Errorf("unable to draw the equity curve")
				continue
			}

			lastPostTime = now
			bbgo.Upload(file)
		}
	}
}

func (s *Strategy) sampleUnrealizedProfit(now time.Time) {
	price := s.lastPrice.Get()
	if price.IsZero() {
		return
	}

	s.equityCurve.AddUnrealized(now, s.Position.UnrealizedProfit(price))
}

func (s *Strategy) drawEquityCurve(now time.Time) (*types.UploadFile, error) {
	config := s.ProfitReport.EquityCurve
	currency := s.makerMarket.QuoteCurrency

	points := s.equityCurve.Points(config.Mode, now.Add(-config.Window.Duration()), now)
	if len(points) == 0 {
		return nil, report.ErrNotEnoughPoints
	}

	first, last := points[0], points[len(points)-1]
	title := fmt.Sprintf("%s %s curve: %s %s (%s) since %s",
		s.Symbol, config.Mode, last.Value, currency,
		style.PnLSignString(last.Value.Sub(first.Value)),
		first.Time.Local().Format("01-02 15:04"))

	data, err := report.RenderCurve(title, currency, points)
	if err != nil {
		return nil, err
	}

	return &types.UploadFile{
		Caption:  title,
		FileType: types.FileTypeImage,
		FileName: fmt.Sprintf("%s-%s-curve.png", s.Symbol, config.Mode),
		Data:     data,
	}, nil
}
