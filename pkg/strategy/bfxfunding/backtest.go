package bfxfunding

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/c9s/bbgo/pkg/types"
)

const day = 24 * time.Hour

// pendingBacktests is the number of the strategy instances of the process still in the backtest
var pendingBacktests atomic.Int32

// backtestMutex runs the backtests of the instances one by one, each holds its whole trade history in memory
var backtestMutex sync.Mutex

// BacktestConfig runs the strategy on the public funding trades in the database.
//
// It needs its own mode since the capital is lent instead of traded: there is no position, and the
// result depends on how the offers get filled and on how long the borrowers keep the loans.
type BacktestConfig struct {
	StartTime types.LooseFormatTime `json:"startTime"`

	// EndTime defaults to now
	EndTime *types.LooseFormatTime `json:"endTime"`

	// FeeRate is the share of the interest that Bitfinex takes
	FeeRate float64 `json:"feeRate"`

	// FillShare is the share of the volume borrowed at or above the rate of our offers that fills them
	FillShare float64 `json:"fillShare"`

	// HoldDays are the scenarios of how long the borrowers keep a loan: at most this many days, zero means
	// the full period. The public trades don't tell when a loan is returned, and a borrower can return it
	// any time, so there is no single result. The first one is the main scenario.
	HoldDays []int `json:"holdDays"`

	// ChannelWindows are the values of channel.window to compare, it defaults to the one of the strategy.
	// The first one is the main scenario.
	ChannelWindows []types.Duration `json:"channelWindows"`

	// OutputDir is where the report is written
	OutputDir string `json:"outputDir"`

	// ExitWhenDone interrupts the process once every backtest in it is done.
	// Do not set it when live strategies are running in the same process.
	ExitWhenDone bool `json:"exitWhenDone"`
}

func (c *BacktestConfig) setDefaults(channelWindow types.Duration) {
	if c.FeeRate == 0 {
		c.FeeRate = 0.15
	}

	if c.FillShare == 0 {
		c.FillShare = 0.1
	}

	if len(c.HoldDays) == 0 {
		c.HoldDays = []int{2, 7, 30, 0}
	}

	if len(c.ChannelWindows) == 0 {
		c.ChannelWindows = []types.Duration{channelWindow}
	}

	if c.OutputDir == "" {
		c.OutputDir = "output/bfxfunding"
	}
}

func (c *BacktestConfig) validate(lookback types.Duration) error {
	if c.StartTime.Time().IsZero() {
		return fmt.Errorf("backtest.startTime is required")
	}

	if c.EndTime != nil && !c.EndTime.Time().After(c.StartTime.Time()) {
		return fmt.Errorf("backtest.endTime must be after backtest.startTime")
	}

	if c.FeeRate < 0 || c.FeeRate >= 1 {
		return fmt.Errorf("backtest.feeRate must be in [0, 1), got %f", c.FeeRate)
	}

	if c.FillShare <= 0 || c.FillShare > 1 {
		return fmt.Errorf("backtest.fillShare must be in (0, 1], got %f", c.FillShare)
	}

	for _, d := range c.HoldDays {
		if d < 0 {
			return fmt.Errorf("backtest.holdDays must not be negative")
		}
	}

	for _, w := range c.ChannelWindows {
		if w <= 0 || w > lookback {
			return fmt.Errorf("backtest.channelWindows must be in (0, lookback], got %s", w.Duration())
		}
	}

	return nil
}

// market is the analysis of the strategy at a time, with only the trades known at that time
type market struct {
	time    time.Time
	zone    HighRateZone
	channel RateChannel
	ok      bool
}

// analyzeHistory runs the analysis in every recompute interval of [start, end)
func (s *Strategy) analyzeHistory(h *tradeHistory, start, end time.Time, channelWindow time.Duration) []market {
	zoneWindow := newRollingWindow(h, s.Lookback.Duration())
	chWindow := newRollingWindow(h, channelWindow)

	var steps []market
	for now := start; now.Before(end); now = now.Add(s.RecomputeInterval.Duration()) {
		zoneWindow.advance(now)
		chWindow.advance(now)

		zone, zoneErr := zoneWindow.highRateZone(now, s.HighRate)
		channel, channelErr := chWindow.rateChannel(s.Channel)
		steps = append(steps, market{time: now, zone: zone, channel: channel, ok: zoneErr == nil && channelErr == nil})
	}

	return steps
}

type simOffer struct {
	trackedOffer
	OfferSpec

	placedAt time.Time

	// loan is the latest loan of the offer, the fills of the same minute are merged into it
	loan *simLoan
}

type simLoan struct {
	Tier     Tier
	Rate     float64
	Period   int
	Amount   float64
	PlacedAt time.Time
	Start    time.Time
	End      time.Time
}

// interest returns the interest before the fee earned in [from, to)
func (l *simLoan) interest(from, to time.Time) (lentDays, interest float64) {
	if l.Start.After(from) {
		from = l.Start
	}

	if l.End.Before(to) {
		to = l.End
	}

	if !to.After(from) {
		return 0, 0
	}

	lentDays = l.Amount * to.Sub(from).Hours() / 24
	return lentDays, lentDays * l.Rate
}

// dailyResult is the result of one UTC day, the interests are before the fee
type dailyResult struct {
	Date time.Time

	// Days is the simulated part of the day
	Days float64

	// LentDays is the lent capital integrated over the day
	LentDays     map[Tier]float64
	Interest     map[Tier]float64
	ChannelUpper float64
	ZoneFloor    float64
}

type simulation struct {
	ChannelWindow time.Duration
	HoldDays      int

	Loans    []*simLoan
	Days     []*dailyResult
	Offers   int
	Canceled int
}

// simulate replays the rebalance loop of the live strategy on the history.
//
// An offer is filled only by the trades after it was placed in which a borrower took a resting offer with
// the same period, at our rate or a higher one: the borrowers are matched with the cheapest offers first,
// so these trades would have reached our offer before.
func (s *Strategy) simulate(h *tradeHistory, steps []market, end time.Time, channelWindow time.Duration, holdDays int) *simulation {
	sim := &simulation{ChannelWindow: channelWindow, HoldDays: holdDays}
	capital := s.Amount.Float64()

	var offers []*simOffer
	var loans []*simLoan
	next := 0
	if len(steps) > 0 {
		next = h.firstAfter(steps[0].time)
	}

	for i, m := range steps {
		until := end
		if i+1 < len(steps) {
			until = steps[i+1].time
		}

		loans = activeLoans(loans, m.time)
		if m.ok {
			offers = s.simRebalance(sim, m, offers, capital, loans)
		}

		// the offers live until the next rebalance
		for ; next < len(h.trades) && h.trades[next].time <= until.UnixMilli(); next++ {
			if t := &h.trades[next]; t.taken {
				filled := s.simFill(h, t, offers, holdDays)
				loans = append(loans, filled...)
				sim.Loans = append(sim.Loans, filled...)
			}
		}

		sim.record(m, until, loans)
	}

	return sim
}

func (h *tradeHistory) firstAfter(t time.Time) int {
	return sort.Search(len(h.trades), func(i int) bool { return h.trades[i].time > t.UnixMilli() })
}

func activeLoans(loans []*simLoan, now time.Time) []*simLoan {
	active := loans[:0]
	for _, l := range loans {
		if l.End.After(now) {
			active = append(active, l)
		}
	}

	return active
}

// simRebalance is rebalance on the simulated account
func (s *Strategy) simRebalance(sim *simulation, m market, offers []*simOffer, capital float64, loans []*simLoan) []*simOffer {
	idle := capital
	var lentHigh float64
	for _, l := range loans {
		idle -= l.Amount
		if m.zone.contains(l.Rate) {
			lentHigh += l.Amount
		}
	}

	var kept []*simOffer
	var keptHigh float64
	for _, o := range offers {
		if o.Amount <= 0 {
			continue
		}

		if s.driftReason(o.Rate, o.Period, o.trackedOffer, m.zone, m.channel) != "" {
			sim.Canceled++
			continue
		}

		idle -= o.Amount
		kept = append(kept, o)
		if o.trackedOffer.Tier == TierHighRate {
			keptHigh += o.Amount
		}
	}

	highTarget := HighRateTarget(capital, m.zone, s.HighRate)
	for _, spec := range s.planOffers(math.Max(idle, 0), math.Max(highTarget-lentHigh-keptHigh, 0), m.zone, m.channel) {
		sim.Offers++
		kept = append(kept, &simOffer{
			trackedOffer: trackedOffer{Tier: spec.Tier, Floor: m.zone.Floor},
			OfferSpec:    spec,
			placedAt:     m.time,
		})
	}

	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Rate < kept[j].Rate })
	return kept
}

// simFill fills the offers, sorted by rate, with our share of the trade and returns the new loans
func (s *Strategy) simFill(h *tradeHistory, t *compactTrade, offers []*simOffer, holdDays int) (filled []*simLoan) {
	rate := h.rates[t.rate]
	available := float64(t.volume) / volumeScale * s.Backtest.FillShare
	for _, o := range offers {
		// half a tick of tolerance for the float comparison
		if available <= 0 || o.Rate > rate+0.5/rateScale {
			break
		}

		if o.Amount <= 0 || o.Period != int(t.period) {
			continue
		}

		amount := math.Min(o.Amount, available)
		available -= amount
		o.Amount -= amount
		if o.Amount < 1/volumeScale {
			amount += o.Amount
			o.Amount = 0
		}

		at := time.UnixMilli(t.time).UTC()
		if o.loan != nil && at.Sub(o.loan.Start) < time.Minute {
			o.loan.Amount += amount
			continue
		}

		days := o.Period
		if holdDays > 0 {
			days = min(days, holdDays)
		}

		o.loan = &simLoan{
			Tier: o.trackedOffer.Tier, Rate: o.Rate, Period: o.Period, Amount: amount,
			PlacedAt: o.placedAt, Start: at, End: at.Add(time.Duration(days) * day),
		}
		filled = append(filled, o.loan)
	}

	return filled
}

func (sim *simulation) record(m market, until time.Time, loans []*simLoan) {
	date := m.time.Truncate(day)
	if n := len(sim.Days); n == 0 || !sim.Days[n-1].Date.Equal(date) {
		sim.Days = append(sim.Days, &dailyResult{
			Date: date, LentDays: map[Tier]float64{}, Interest: map[Tier]float64{},
		})
	}

	d := sim.Days[len(sim.Days)-1]
	d.Days += until.Sub(m.time).Hours() / 24
	d.ChannelUpper = m.channel.Upper
	d.ZoneFloor = m.zone.Floor
	for _, l := range loans {
		lentDays, interest := l.interest(m.time, until)
		d.LentDays[l.Tier] += lentDays
		d.Interest[l.Tier] += interest
	}
}

// loadHistory loads the trades in [from, to), and syncs them first when the stored ones don't cover the range
func (s *Strategy) loadHistory(ctx context.Context, from, to time.Time) (*tradeHistory, error) {
	first, last, ok, err := s.tradeService.StoredRange(ctx, s.Currency)
	if err != nil {
		return nil, err
	}

	if !ok || first.After(from.Add(day)) || last.Before(to.Add(-day)) {
		s.logger.Infof("the stored funding trades do not cover %s ~ %s, syncing...", formatDate(from), formatDate(to))
		if _, err := s.tradeService.Sync(ctx, s.client, s.Currency, from); err != nil {
			return nil, err
		}
	}

	// the rows are converted chunk by chunk, months of trades take gigabytes otherwise
	const chunk = 7 * day
	chunks := make([][]rawTrade, int(math.Ceil(float64(to.Sub(from))/float64(chunk))))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	for i := range chunks {
		g.Go(func() error {
			start := from.Add(time.Duration(i) * chunk)
			end := start.Add(chunk)
			if end.After(to) {
				end = to
			}

			trades, err := s.tradeService.Query(gctx, s.Currency, start, end)
			if err != nil {
				return err
			}

			chunks[i] = make([]rawTrade, len(trades))
			for j, t := range trades {
				chunks[i][j] = toRawTrade(t)
			}

			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, fmt.Errorf("unable to load the funding trades: %w", err)
	}

	var raws []rawTrade
	for i, c := range chunks {
		raws = append(raws, c...)
		chunks[i] = nil
	}

	if len(raws) == 0 {
		return nil, errNoTrades
	}

	return newTradeHistory(raws), nil
}

func (s *Strategy) backtest(ctx context.Context) (*backtestReport, error) {
	cfg := s.Backtest
	start, end := cfg.StartTime.Time().UTC(), time.Now().UTC().Truncate(time.Hour)
	if cfg.EndTime != nil {
		end = cfg.EndTime.Time().UTC()
	}

	h, err := s.loadHistory(ctx, start.Add(-s.Lookback.Duration()), end)
	if err != nil {
		return nil, err
	}

	s.logger.Infof("loaded %d funding trades, simulating %s ~ %s...", len(h.trades), formatDate(start), formatDate(end))
	if warmUp := start.Sub(time.UnixMilli(h.trades[0].time)); warmUp < s.Lookback.Duration()-day {
		s.logger.Warnf("only %.0f days of history before the start time, the lookback is %.0f days",
			warmUp.Hours()/24, s.Lookback.Duration().Hours()/24)
	}

	sims := make([]*simulation, len(cfg.ChannelWindows)*len(cfg.HoldDays))
	g, _ := errgroup.WithContext(ctx)
	for i, window := range cfg.ChannelWindows {
		g.Go(func() error {
			steps := s.analyzeHistory(h, start, end, window.Duration())
			var wg sync.WaitGroup
			for j, holdDays := range cfg.HoldDays {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sims[i*len(cfg.HoldDays)+j] = s.simulate(h, steps, end, window.Duration(), holdDays)
				}()
			}

			wg.Wait()
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	return s.newBacktestReport(h, start, end, sims), nil
}

func (s *Strategy) runBacktest(ctx context.Context) {
	func() {
		backtestMutex.Lock()
		defer backtestMutex.Unlock()

		report, err := s.backtest(ctx)
		if err != nil {
			s.logger.WithError(err).Error("the backtest failed")
			return
		}

		path, err := report.write(s.Backtest.OutputDir)
		if err != nil {
			s.logger.WithError(err).Error("unable to write the backtest report")
			return
		}

		s.logger.Infof("%s\nreport: %s", report, path)
	}()

	if pendingBacktests.Add(-1) == 0 && s.Backtest.ExitWhenDone {
		if p, err := os.FindProcess(os.Getpid()); err == nil {
			_ = p.Signal(os.Interrupt)
		}
	}
}

func formatDate(t time.Time) string {
	return t.UTC().Format("2006-01-02")
}
