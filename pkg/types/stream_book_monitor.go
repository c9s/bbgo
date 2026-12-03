package types

import (
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/time/rate"
)

// invalidBookLogInterval is the minimum time between two log messages about
// invalid order book updates from the same monitor.
const invalidBookLogInterval = time.Minute

var streamBookStaleMetrics = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "bbgo_stream_order_book_stale",
		Help: "whether a stream order book's update frequency is too low (stale): 1 = stale, 0 = fresh",
	}, []string{"strategy_type", "strategy_id", "symbol", "exchange"})

var streamBookReconnectMetrics = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "bbgo_stream_order_book_reconnect_total",
		Help: "number of times a stale stream order book triggered a reconnect of its websocket stream",
	}, []string{"strategy_type", "strategy_id", "symbol", "exchange"})

func init() {
	prometheus.MustRegister(streamBookStaleMetrics, streamBookReconnectMetrics)
}

// StreamBookMonitor tracks whether a StreamOrderBook is still receiving
// update/snapshot events from its websocket stream often enough. When the
// time since the last event exceeds StaleThreshold, IsStale reports true so
// the caller can call ReconnectIfStale explicitly. This type never acts on its
// own.
//
// The recovery is a reconnect of the book's stream rather than a REST depth
// poll: the stream tracks the venue's sequence ids, and a REST snapshot loaded
// into the book would bypass that tracking and corrupt the book once diffs
// resume. A reconnect resets the book (StreamOrderBook.BindStream resets it on
// OnDisconnect) and lets the stream rebuild it from a properly sequenced
// snapshot. Only use it on a book whose stream is dedicated to that book.
type StreamBookMonitor struct {
	// Enabled enables the staleness tracking and reconnect fallback.
	Enabled bool `json:"enabled"`

	// StaleThreshold is the maximum acceptable time since the last order book
	// update/snapshot event before the book is considered stale.
	StaleThreshold Duration `json:"staleThreshold"`

	// ReconnectCooldown is the minimum time between two reconnects triggered
	// by ReconnectIfStale. The book stays stale until the first valid event
	// after a reconnect, which takes at least the stream's own reconnect
	// cool-down, so without this every quote tick would request another one.
	ReconnectCooldown Duration `json:"reconnectCooldown"`

	book *StreamOrderBook

	// strategyType and strategyID label the metrics; set via SetStrategy,
	// they default to "".
	strategyType string
	strategyID   string

	mu            sync.Mutex
	lastEventTime time.Time

	lastReconnectTime time.Time

	// invalidBookLogLimiter throttles the log message recordSnapshot emits for an
	// invalid snapshot, which can otherwise arrive on every event.
	invalidBookLogLimiter *rate.Limiter

	// staleMetric mirrors bbgo_connection_status: 1 = stale, 0 = fresh.
	staleMetric prometheus.Gauge

	reconnectMetric prometheus.Counter
}

func (m *StreamBookMonitor) Defaults() error {
	if m.StaleThreshold == 0 {
		m.StaleThreshold = Duration(5 * time.Second)
	}
	if m.ReconnectCooldown == 0 {
		m.ReconnectCooldown = Duration(time.Minute)
	}
	return nil
}

func (m *StreamBookMonitor) Validate() error {
	if m.StaleThreshold <= 0 {
		return fmt.Errorf("streamBookMonitor.staleThreshold must be positive")
	}
	if m.ReconnectCooldown <= 0 {
		return fmt.Errorf("streamBookMonitor.reconnectCooldown must be positive")
	}
	if m.ReconnectCooldown < m.StaleThreshold {
		logger.Warnf("streamBookMonitor.reconnectCooldown (%s) is shorter than staleThreshold (%s), the stream may be reconnected before it can resync",
			m.ReconnectCooldown.Duration(), m.StaleThreshold.Duration())
	}
	return nil
}

// SetStrategy sets the strategy_type (s.ID()) and strategy_id
// (s.InstanceID()) metric labels. Call before Bind; the labels default to "".
func (m *StreamBookMonitor) SetStrategy(s StrategyIDProvider) {
	m.strategyType = s.ID()
	m.strategyID = s.InstanceID()
}

// Bind attaches the monitor to book's OnUpdate/OnSnapshot callbacks and binds
// the Prometheus metrics using the book's symbol/exchange labels and the
// strategy labels set by SetStrategy (read at Bind time). Call after
// book.BindStream.
func (m *StreamBookMonitor) Bind(book *StreamOrderBook) {
	m.book = book
	labels := prometheus.Labels{
		"strategy_type": m.strategyType,
		"strategy_id":   m.strategyID,
		"symbol":        book.Symbol,
		"exchange":      string(book.Exchange),
	}
	m.staleMetric = streamBookStaleMetrics.With(labels)
	m.reconnectMetric = streamBookReconnectMetrics.With(labels)
	m.invalidBookLogLimiter = rate.NewLimiter(rate.Every(invalidBookLogInterval), 1)

	book.OnUpdate(func(update SliceOrderBook) { m.recordUpdate(update) })
	book.OnSnapshot(func(snapshot SliceOrderBook) { m.recordSnapshot(snapshot) })
}

// recordSnapshot marks the book fresh only if snapshot.IsValid() — a snapshot
// with an empty side or a crossed bid/ask does not advance lastEventTime, and
// is logged at most once per invalidBookLogInterval. Either way, the stale
// metric is refreshed.
func (m *StreamBookMonitor) recordSnapshot(snapshot SliceOrderBook) {
	if ok, err := snapshot.IsValid(); ok {
		m.markFresh(snapshot.Time)
	} else if m.invalidBookLogLimiter != nil && m.invalidBookLogLimiter.Allow() {
		logger.WithError(err).Warnf("%s %s order book snapshot is invalid, not counting it as a fresh update: %s",
			m.book.Exchange, snapshot.Symbol, err.Error())
	}

	m.refreshStaleMetric()
}

// recordUpdate marks the book fresh if the update carries at least one price
// level on either side. An update is a diff, so it may legitimately touch
// only one side and is not checked for a crossed bid/ask; an update with both
// sides empty is ignored. Either way, the stale metric is refreshed.
func (m *StreamBookMonitor) recordUpdate(update SliceOrderBook) {
	if len(update.Bids) > 0 || len(update.Asks) > 0 {
		m.markFresh(update.Time)
	}

	m.refreshStaleMetric()
}

// markFresh sets lastEventTime to t, falling back to time.Now if the
// exchange doesn't report an event time.
func (m *StreamBookMonitor) markFresh(t time.Time) {
	m.mu.Lock()
	m.lastEventTime = defaultTime(t, time.Now)
	m.mu.Unlock()
}

// refreshStaleMetric sets the stale metric from the current staleness state,
// via the same check IsStale uses.
func (m *StreamBookMonitor) refreshStaleMetric() {
	if m.isStale(time.Now()) {
		m.staleMetric.Set(1)
	} else {
		m.staleMetric.Set(0)
	}
}

// isStale reports whether lastEventTime is zero (no event observed yet) or
// now has moved more than StaleThreshold past it. Pure state read, with no
// metric side effect — IsStale and refreshStaleMetric both use it and handle
// updating the stale metric themselves.
func (m *StreamBookMonitor) isStale(now time.Time) bool {
	m.mu.Lock()
	lastEventTime := m.lastEventTime
	m.mu.Unlock()

	return lastEventTime.IsZero() || now.Sub(lastEventTime) > m.StaleThreshold.Duration()
}

// IsStale reports whether the book hasn't received an update/snapshot event
// for longer than StaleThreshold as of now, and updates the stale metric
// accordingly. Returns true before any event has been observed: a book that
// hasn't received even its first snapshot is stale by definition.
func (m *StreamBookMonitor) IsStale(now time.Time) bool {
	stale := m.isStale(now)
	if stale {
		m.staleMetric.Set(1)
	} else {
		m.staleMetric.Set(0)
	}

	return stale
}

// ReconnectIfStale reconnects the bound book's stream if the book is stale as
// of now and no reconnect was requested within ReconnectCooldown. It returns
// true if a reconnect was requested. The reconnect is asynchronous: the book
// is reset on disconnect and stays stale until the stream delivers a fresh
// snapshot.
func (m *StreamBookMonitor) ReconnectIfStale(now time.Time) bool {
	if !m.IsStale(now) {
		return false
	}

	if m.book == nil || m.book.Stream == nil {
		return false
	}

	m.mu.Lock()
	if !m.lastReconnectTime.IsZero() && now.Sub(m.lastReconnectTime) < m.ReconnectCooldown.Duration() {
		m.mu.Unlock()
		return false
	}
	m.lastReconnectTime = now
	m.mu.Unlock()

	logger.Warnf("%s %s order book is stale (no update for over %s), reconnecting its stream",
		m.book.Exchange, m.book.Symbol, m.StaleThreshold.Duration())

	m.book.Stream.Reconnect()
	if m.reconnectMetric != nil {
		m.reconnectMetric.Inc()
	}
	return true
}
