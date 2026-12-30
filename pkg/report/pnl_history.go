package report

import (
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// DefaultPnLHistoryLimit is the default number of records a PnLHistory keeps.
const DefaultPnLHistoryLimit = 40000

// PnLRecord is one realized PnL. It only keeps what the aggregation needs,
// types.Profit is several times larger and also holds on to its trade.
type PnLRecord struct {
	Time      time.Time        `json:"time"`
	Profit    fixedpoint.Value `json:"profit"`
	NetProfit fixedpoint.Value `json:"netProfit"`
}

// PnLSummary is the sum of the realized PnL in [StartTime, EndTime).
type PnLSummary struct {
	StartTime time.Time `json:"startTime"`
	EndTime   time.Time `json:"endTime"`

	// Count is the number of the trades that realized a PnL
	Count int `json:"count"`

	Profit      fixedpoint.Value `json:"profit"`
	NetProfit   fixedpoint.Value `json:"netProfit"`
	GrossProfit fixedpoint.Value `json:"grossProfit"`
	GrossLoss   fixedpoint.Value `json:"grossLoss"`
}

func (s *PnLSummary) add(r PnLRecord) {
	s.Count++
	s.Profit = s.Profit.Add(r.Profit)
	s.NetProfit = s.NetProfit.Add(r.NetProfit)
	if r.Profit.Sign() > 0 {
		s.GrossProfit = s.GrossProfit.Add(r.Profit)
	} else {
		s.GrossLoss = s.GrossLoss.Add(r.Profit)
	}
}

// PnLHistory keeps every realized PnL in memory, ordered by the trade time.
//
// The time frame is chosen when the history is read, not when a profit is
// added, so the same records can be viewed in any window. Nothing in here reads
// the wall clock, which keeps it usable in back-testing.
type PnLHistory struct {
	mu      sync.Mutex
	limit   int
	records []PnLRecord

	// added is the net profit of every Add, including the records that were dropped since
	added fixedpoint.Value

	// since is the time the records are complete from, zero means that nothing is missing
	since time.Time
}

// NewPnLHistory creates a history that keeps the latest limit records.
// since is the time the caller starts adding the profits.
func NewPnLHistory(limit int, since time.Time) *PnLHistory {
	if limit <= 0 {
		limit = DefaultPnLHistoryLimit
	}

	return &PnLHistory{limit: limit, since: since}
}

// Limit returns the maximum number of the records
func (h *PnLHistory) Limit() int {
	return h.limit
}

// Len returns the number of the records
func (h *PnLHistory) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	return len(h.records)
}

// Since returns the time the records are complete from.
// Zero means that no earlier record is known to be missing.
func (h *PnLHistory) Since() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.since
}

// Add adds a realized profit. The profit of a recovered trade may arrive late,
// it is inserted at the time it was traded.
func (h *PnLHistory) Add(profit *types.Profit) {
	if profit == nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	r := newPnLRecord(profit)
	i := sort.Search(len(h.records), func(i int) bool {
		return h.records[i].Time.After(r.Time)
	})
	h.records = slices.Insert(h.records, i, r)
	h.added = h.added.Add(r.NetProfit)
	h.trim()
}

// Backfill adds the profits that were realized before the history was created.
// profits must be the latest ones, up to Limit(): fewer than that means there is
// nothing older, so the history becomes complete.
func (h *PnLHistory) Backfill(profits []types.Profit) {
	h.mu.Lock()
	defer h.mu.Unlock()

	for i := range profits {
		h.records = append(h.records, newPnLRecord(&profits[i]))
	}

	slices.SortStableFunc(h.records, func(a, b PnLRecord) int {
		return a.Time.Compare(b.Time)
	})

	h.since = time.Time{}
	if len(profits) >= h.limit {
		h.since = h.records[0].Time
	}

	h.trim()
}

func (h *PnLHistory) trim() {
	if n := len(h.records) - h.limit; n > 0 {
		h.records = h.records[n:]
		h.since = h.records[0].Time
	}
}

// Summary sums the PnL in [from, to). A zero to means no upper bound, use it for
// "the last N hours": the exchange clock can be slightly ahead of ours.
func (h *PnLHistory) Summary(from, to time.Time) PnLSummary {
	h.mu.Lock()
	defer h.mu.Unlock()

	s := PnLSummary{StartTime: from, EndTime: to}
	for _, r := range h.between(from, to) {
		s.add(r)
	}
	return s
}

// Buckets splits [from, to) by size and sums the PnL of each bucket, including
// the empty ones. The buckets are aligned to the clock in UTC, so 1h buckets
// start on the hour, and the first one starts at or before from. A zero from
// means the first record.
func (h *PnLHistory) Buckets(size time.Duration, from, to time.Time) []PnLSummary {
	h.mu.Lock()
	defer h.mu.Unlock()

	if from.IsZero() && len(h.records) > 0 {
		from = h.records[0].Time
	}

	if size <= 0 || from.IsZero() || !from.Before(to) {
		return nil
	}

	var buckets []PnLSummary
	for start := from.Truncate(size); start.Before(to); start = start.Add(size) {
		b := PnLSummary{StartTime: start, EndTime: start.Add(size)}

		end := b.EndTime
		if end.After(to) {
			end = to
		}

		for _, r := range h.between(start, end) {
			b.add(r)
		}
		buckets = append(buckets, b)
	}
	return buckets
}

// cumulative returns the running net profit in [from, to), given its value when
// the history was created. It is computed backwards from the current value, so
// the records that are missing from the past do not shift it. The first and the
// last points are the boundaries, from is moved to the first complete record.
func (h *PnLHistory) cumulative(start fixedpoint.Value, from, to time.Time) []CurvePoint {
	h.mu.Lock()
	defer h.mu.Unlock()

	if from.Before(h.since) {
		from = h.since
	}
	if !from.Before(to) {
		return nil
	}

	value := start.Add(h.added)
	for _, r := range h.between(from, time.Time{}) {
		value = value.Sub(r.NetProfit)
	}

	points := []CurvePoint{{Time: from, Value: value}}
	for _, r := range h.between(from, to) {
		value = value.Add(r.NetProfit)
		points = append(points, CurvePoint{Time: r.Time, Value: value})
	}
	return append(points, CurvePoint{Time: to, Value: value})
}

// between returns the records in [from, to), the caller must hold the lock
func (h *PnLHistory) between(from, to time.Time) []PnLRecord {
	begin := h.search(from)
	end := len(h.records)
	if !to.IsZero() {
		end = h.search(to)
	}

	if begin >= end {
		return nil
	}
	return h.records[begin:end]
}

// search returns the index of the first record that is not before t
func (h *PnLHistory) search(t time.Time) int {
	return sort.Search(len(h.records), func(i int) bool {
		return !h.records[i].Time.Before(t)
	})
}

func newPnLRecord(profit *types.Profit) PnLRecord {
	return PnLRecord{
		Time:      profit.TradedAt,
		Profit:    profit.Profit,
		NetProfit: profit.NetProfit,
	}
}
