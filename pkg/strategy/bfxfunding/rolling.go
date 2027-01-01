package bfxfunding

import (
	"math"
	"sort"
	"time"

	"github.com/c9s/bbgo/pkg/service/bfxservice"
)

const (
	rateScale = 1e8

	// volumeScale keeps the sum of months of volume within int64
	volumeScale = 1e6
)

// compactTrade is a funding trade of the backtest history. The rates are indexes into
// tradeHistory.rates, so that the volumes can be kept in Fenwick trees.
type compactTrade struct {
	time int64 // unix milliseconds

	// volume is the absolute amount in 1/volumeScale
	volume int64

	rate int32

	// periodRate is the index of the rate in the rates of the period
	periodRate int32

	period uint8

	// taken is true when a borrower took a resting offer
	taken bool
}

// tradeHistory is the immutable trades of a backtest, it's shared by the concurrent simulations
type tradeHistory struct {
	trades []compactTrade

	// rates is the sorted distinct rates, periodRates is the same for each loan period
	rates       []float64
	periodRates [maxFundingPeriod + 1][]float64
}

type rawTrade struct {
	time   int64
	volume int64
	tick   int32
	period uint8
	taken  bool
}

func toRawTrade(t bfxservice.FundingTrade) rawTrade {
	return rawTrade{
		time:   t.Time.Time().UnixMilli(),
		volume: int64(math.Round(t.Amount.Abs().Float64() * volumeScale)),
		tick:   int32(math.Round(t.Rate.Float64() * rateScale)),
		period: uint8(clampPeriod(t.Period)), //nolint:gosec // at most 120
		// Bitfinex reports the trades of a borrower taking an offer with a negative amount
		taken: t.Amount.Sign() < 0,
	}
}

// newTradeHistory indexes the trades, which must be sorted by time
func newTradeHistory(raws []rawTrade) *tradeHistory {
	all := make(map[int32]int32)
	var byPeriod [maxFundingPeriod + 1]map[int32]int32
	for _, r := range raws {
		all[r.tick] = 0
		if byPeriod[r.period] == nil {
			byPeriod[r.period] = make(map[int32]int32)
		}

		byPeriod[r.period][r.tick] = 0
	}

	h := &tradeHistory{rates: indexTicks(all), trades: make([]compactTrade, len(raws))}
	for p, ticks := range byPeriod {
		h.periodRates[p] = indexTicks(ticks)
	}

	for i, r := range raws {
		h.trades[i] = compactTrade{
			time: r.time, volume: r.volume, rate: all[r.tick],
			periodRate: byPeriod[r.period][r.tick], period: r.period, taken: r.taken,
		}
	}

	return h
}

// indexTicks sets the values of ticks to their sorted positions and returns the sorted rates
func indexTicks(ticks map[int32]int32) []float64 {
	sorted := make([]int32, 0, len(ticks))
	for t := range ticks {
		sorted = append(sorted, t)
	}

	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	rates := make([]float64, len(sorted))
	for i, t := range sorted {
		ticks[t] = int32(i)
		rates[i] = float64(t) / rateScale
	}

	return rates
}

// fenwick is a binary indexed tree of volumes
type fenwick []int64

func newFenwick(n int) fenwick { return make(fenwick, n+1) }

func (f fenwick) add(i int, v int64) {
	for i++; i < len(f); i += i & -i {
		f[i] += v
	}
}

// sum returns the volume of the first n positions
func (f fenwick) sum(n int) (total int64) {
	for ; n > 0; n -= n & -n {
		total += f[n]
	}

	return total
}

// search returns the first position at which the cumulative volume reaches target
func (f fenwick) search(target int64) int {
	size := len(f) - 1
	step := 1
	for step*2 <= size {
		step *= 2
	}

	pos := 0
	for ; step > 0; step /= 2 {
		if next := pos + step; next <= size && f[next] < target {
			pos = next
			target -= f[next]
		}
	}

	return min(pos, size-1)
}

// rollingWindow keeps the volumes of the trades in a moving time window, so that the analysis
// of analyzer.go does not have to sort millions of trades in every step of a backtest.
type rollingWindow struct {
	history *tradeHistory
	length  int64 // milliseconds

	// trades[tail:head] are in the window
	head, tail int

	volumes  fenwick
	byPeriod [maxFundingPeriod + 1]fenwick
	total    int64
}

func newRollingWindow(h *tradeHistory, length time.Duration) *rollingWindow {
	w := &rollingWindow{history: h, length: length.Milliseconds(), volumes: newFenwick(len(h.rates))}
	for p, rates := range h.periodRates {
		if len(rates) > 0 {
			w.byPeriod[p] = newFenwick(len(rates))
		}
	}

	return w
}

func (w *rollingWindow) update(t *compactTrade, volume int64) {
	w.volumes.add(int(t.rate), volume)
	w.byPeriod[t.period].add(int(t.periodRate), volume)
	w.total += volume
}

// advance moves the window to [now - length, now]
func (w *rollingWindow) advance(now time.Time) {
	end := now.UnixMilli()
	trades := w.history.trades
	for w.head < len(trades) && trades[w.head].time <= end {
		w.update(&trades[w.head], trades[w.head].volume)
		w.head++
	}

	for w.tail < w.head && trades[w.tail].time < end-w.length {
		w.update(&trades[w.tail], -trades[w.tail].volume)
		w.tail++
	}
}

// percentile is weightedPercentile on the rates in [from, to)
func (w *rollingWindow) percentile(p float64, from, to int) float64 {
	base := w.volumes.sum(from)
	volume := w.volumes.sum(to) - base
	target := base + max(int64(math.Ceil(float64(volume)*p)), 1)
	return w.history.rates[w.volumes.search(target)]
}

// periods returns the volume distribution of the loan periods of the trades in [low, high]
func (w *rollingWindow) periods(low, high func(rate float64) bool) []PeriodVolume {
	var dist []PeriodVolume
	var total float64
	for p, f := range w.byPeriod {
		if f == nil {
			continue
		}

		from, to := rateRange(w.history.periodRates[p], low, high)
		if v := f.sum(to) - f.sum(from); v > 0 {
			dist = append(dist, PeriodVolume{Period: p, Volume: float64(v) / volumeScale})
			total += float64(v) / volumeScale
		}
	}

	for i := range dist {
		dist[i].Share = dist[i].Volume / total
	}

	sort.SliceStable(dist, func(i, j int) bool { return dist[i].Volume > dist[j].Volume })
	return dist
}

// rateRange returns the index range of the rates that satisfy both the bounds
func rateRange(rates []float64, low, high func(rate float64) bool) (from, to int) {
	from = sort.Search(len(rates), func(i int) bool { return low(rates[i]) })
	to = sort.Search(len(rates), func(i int) bool { return !high(rates[i]) })
	return from, max(from, to)
}

func mainPeriod(dist []PeriodVolume) int {
	if len(dist) == 0 {
		return minFundingPeriod
	}

	return dist[0].Period
}

// highRateZone is AnalyzeHighRateZone on the window
func (w *rollingWindow) highRateZone(now time.Time, cfg HighRateConfig) (HighRateZone, error) {
	if w.head == w.tail || w.total <= 0 {
		return HighRateZone{}, errNoTrades
	}

	rates := w.history.rates
	zone := HighRateZone{
		Floor:       w.percentile(cfg.Percentile, 0, len(rates)),
		Ceil:        w.percentile(cfg.CeilPercentile, 0, len(rates)),
		TotalVolume: float64(w.total) / volumeScale,
		Trades:      w.head - w.tail,
		Days:        math.Max(float64(now.UnixMilli()-w.history.trades[w.tail].time)/86400e3, 1.0),
	}

	aboveFloor := func(r float64) bool { return r >= zone.Floor }
	from, _ := rateRange(rates, aboveFloor, aboveFloor)
	zone.Volume = float64(w.total-w.volumes.sum(from)) / volumeScale
	zone.DailyVolume = zone.Volume / zone.Days
	zone.Periods = w.periods(aboveFloor, func(float64) bool { return true })
	zone.Period = mainPeriod(zone.Periods)
	zone.Levels = w.rateLevels(from, zone.Floor, zone.Ceil, cfg.Levels)
	return zone, nil
}

// rateLevels is the same as rateLevels in analyzer.go, from is the index of the floor
func (w *rollingWindow) rateLevels(from int, floor, ceil float64, n int) []RateLevel {
	width := (ceil - floor) / float64(n)
	if width <= 0 {
		return []RateLevel{{Rate: floor, Weight: 1.0}}
	}

	rates := w.history.rates
	end := sort.Search(len(rates), func(i int) bool { return rates[i] > ceil })
	total := w.volumes.sum(end) - w.volumes.sum(from)

	var levels []RateLevel
	for i := 0; i < n; i++ {
		to := end
		if i < n-1 {
			to = from + sort.Search(end-from, func(j int) bool { return int((rates[from+j]-floor)/width) > i })
		}

		if volume := w.volumes.sum(to) - w.volumes.sum(from); volume > 0 {
			levels = append(levels, RateLevel{
				Rate:   w.percentile(0.5, from, to),
				Weight: float64(volume) / float64(total),
			})
		}

		from = to
	}

	return levels
}

// rateChannel is AnalyzeRateChannel on the window
func (w *rollingWindow) rateChannel(cfg ChannelConfig) (RateChannel, error) {
	if w.head == w.tail || w.total <= 0 {
		return RateChannel{}, errNoTrades
	}

	n := len(w.history.rates)
	ch := RateChannel{
		Lower:  w.percentile(cfg.LowerPercentile, 0, n),
		Mid:    w.percentile(0.5, 0, n),
		Upper:  w.percentile(cfg.UpperPercentile, 0, n),
		Volume: float64(w.total) / volumeScale,
		Trades: w.head - w.tail,
	}

	tolerance := ch.Upper * cfg.PeriodRateTolerance
	ch.Periods = w.periods(
		func(r float64) bool { return ch.Upper-r <= tolerance },
		func(r float64) bool { return r-ch.Upper <= tolerance },
	)
	ch.Period = mainPeriod(ch.Periods)
	return ch, nil
}
