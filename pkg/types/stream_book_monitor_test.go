package types

import (
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

func newTestStreamBookMonitor() (*StreamBookMonitor, *StreamOrderBook) {
	m := &StreamBookMonitor{
		Enabled:           true,
		StaleThreshold:    Duration(5 * time.Second),
		ReconnectCooldown: Duration(time.Minute),
	}

	book := NewStreamBook("BTCUSDT", ExchangeBinance)
	m.Bind(book)

	return m, book
}

// reconnectCountingStream is a Stream whose Reconnect only counts calls.
type reconnectCountingStream struct {
	*StandardStream
	reconnectN int
}

func (s *reconnectCountingStream) Reconnect() { s.reconnectN++ }

func newTestStreamBookMonitorWithStream() (*StreamBookMonitor, *StreamOrderBook, *reconnectCountingStream) {
	m := &StreamBookMonitor{
		Enabled:           true,
		StaleThreshold:    Duration(5 * time.Second),
		ReconnectCooldown: Duration(time.Minute),
	}

	stream := &reconnectCountingStream{StandardStream: &StandardStream{}}
	book := NewStreamBook("BTCUSDT", ExchangeBinance)
	book.BindStream(stream)
	m.Bind(book)

	return m, book, stream
}

// validOrderBook returns a SliceOrderBook with a non-empty, non-crossed
// bid/ask, i.e. one that passes SliceOrderBook.IsValid().
func validOrderBook(symbol string, t time.Time) SliceOrderBook {
	return SliceOrderBook{
		Symbol: symbol,
		Time:   t,
		Bids:   PriceVolumeSlice{{Price: fixedpoint.NewFromInt(100), Volume: fixedpoint.NewFromInt(1)}},
		Asks:   PriceVolumeSlice{{Price: fixedpoint.NewFromInt(101), Volume: fixedpoint.NewFromInt(1)}},
	}
}

func TestStreamBookMonitor_Defaults(t *testing.T) {
	m := &StreamBookMonitor{Enabled: true}
	assert.NoError(t, m.Defaults())
	assert.Equal(t, 5*time.Second, m.StaleThreshold.Duration())
	assert.Equal(t, time.Minute, m.ReconnectCooldown.Duration())
}

func TestStreamBookMonitor_Validate(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		m := &StreamBookMonitor{Enabled: true, StaleThreshold: Duration(5 * time.Second), ReconnectCooldown: Duration(time.Minute)}
		assert.NoError(t, m.Validate())
	})

	t.Run("non-positive reconnect cooldown", func(t *testing.T) {
		m := &StreamBookMonitor{Enabled: true, StaleThreshold: Duration(5 * time.Second)}
		assert.Error(t, m.Validate())

		m.ReconnectCooldown = Duration(-time.Second)
		assert.Error(t, m.Validate())
	})

	t.Run("non-positive threshold", func(t *testing.T) {
		m := &StreamBookMonitor{Enabled: true, ReconnectCooldown: Duration(time.Minute)}
		assert.Error(t, m.Validate())

		m.StaleThreshold = Duration(-time.Second)
		assert.Error(t, m.Validate())
	})
}

func TestStreamBookMonitor_IsStale(t *testing.T) {
	m, _ := newTestStreamBookMonitor()
	now := time.Now()

	t.Run("no event observed yet", func(t *testing.T) {
		assert.True(t, m.IsStale(now), "a book that hasn't received its first snapshot is stale by definition")
	})

	t.Run("recent event within threshold", func(t *testing.T) {
		m.lastEventTime = now
		assert.False(t, m.IsStale(now.Add(time.Second)))
	})

	t.Run("long gap since last event", func(t *testing.T) {
		m.lastEventTime = now
		assert.True(t, m.IsStale(now.Add(10*time.Second)))
	})
}

func TestStreamBookMonitor_recordEvent(t *testing.T) {
	m, book := newTestStreamBookMonitor()

	assert.True(t, m.lastEventTime.IsZero())
	assert.True(t, m.IsStale(time.Now()))

	book.EmitUpdate(validOrderBook(book.Symbol, time.Now()))
	assert.False(t, m.lastEventTime.IsZero())
	assert.False(t, m.IsStale(time.Now()))

	firstEventTime := m.lastEventTime
	book.EmitUpdate(validOrderBook(book.Symbol, time.Now()))
	assert.True(t, m.lastEventTime.After(firstEventTime))
}

func TestStreamBookMonitor_recordEvent_usesServerTime(t *testing.T) {
	m, book := newTestStreamBookMonitor()

	serverTime := time.Now().Add(-time.Minute)
	book.EmitUpdate(validOrderBook(book.Symbol, serverTime))
	assert.True(t, m.lastEventTime.Equal(serverTime), "lastEventTime should track the event's own server time")
}

func TestStreamBookMonitor_recordEvent_fallsBackToNowWhenServerTimeIsZero(t *testing.T) {
	m, book := newTestStreamBookMonitor()

	before := time.Now()
	book.EmitUpdate(validOrderBook(book.Symbol, time.Time{}))
	after := time.Now()

	assert.False(t, m.lastEventTime.Before(before))
	assert.False(t, m.lastEventTime.After(after))
}

func TestStreamBookMonitor_recordUpdate(t *testing.T) {
	pv := func(price int64) PriceVolumeSlice {
		return PriceVolumeSlice{{Price: fixedpoint.NewFromInt(price), Volume: fixedpoint.NewFromInt(1)}}
	}

	t.Run("empty sides are ignored", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitUpdate(SliceOrderBook{Symbol: book.Symbol, Time: time.Now()})
		assert.True(t, m.lastEventTime.IsZero(), "an update with no bids/asks must not count as a fresh event")
	})

	t.Run("bid-only update records", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitUpdate(SliceOrderBook{Symbol: book.Symbol, Time: time.Now(), Bids: pv(100)})
		assert.False(t, m.lastEventTime.IsZero())
	})

	t.Run("ask-only update records", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitUpdate(SliceOrderBook{Symbol: book.Symbol, Time: time.Now(), Asks: pv(101)})
		assert.False(t, m.lastEventTime.IsZero())
	})

	t.Run("crossed update records", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitUpdate(SliceOrderBook{Symbol: book.Symbol, Time: time.Now(), Bids: pv(200), Asks: pv(100)})
		assert.False(t, m.lastEventTime.IsZero(), "an update is a diff and is not checked for a crossed bid/ask")
	})
}

func TestStreamBookMonitor_recordSnapshot(t *testing.T) {
	pv := func(price int64) PriceVolumeSlice {
		return PriceVolumeSlice{{Price: fixedpoint.NewFromInt(price), Volume: fixedpoint.NewFromInt(1)}}
	}

	t.Run("empty side is ignored", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitSnapshot(SliceOrderBook{Symbol: book.Symbol, Time: time.Now(), Bids: pv(100)})
		assert.True(t, m.lastEventTime.IsZero(), "a snapshot with an empty side must not count as a fresh event")
	})

	t.Run("crossed snapshot is ignored", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitSnapshot(SliceOrderBook{Symbol: book.Symbol, Time: time.Now(), Bids: pv(200), Asks: pv(100)})
		assert.True(t, m.lastEventTime.IsZero(), "a crossed snapshot must not count as a fresh event")
	})

	t.Run("valid snapshot following an invalid one records", func(t *testing.T) {
		m, book := newTestStreamBookMonitor()

		book.EmitSnapshot(SliceOrderBook{Symbol: book.Symbol, Time: time.Now()})
		assert.True(t, m.lastEventTime.IsZero())

		book.EmitSnapshot(validOrderBook(book.Symbol, time.Now()))
		assert.False(t, m.lastEventTime.IsZero())
	})
}

func TestStreamBookMonitor_recordSnapshot_rateLimitsInvalidSnapshotLog(t *testing.T) {
	hook := logrustest.NewLocal(logger.Logger)
	defer hook.Reset()

	_, book := newTestStreamBookMonitor()

	countInvalidLogs := func() int {
		n := 0
		for _, e := range hook.AllEntries() {
			if e.Level == logrus.WarnLevel && e.Data[logrus.ErrorKey] != nil &&
				strings.Contains(e.Message, "order book snapshot is invalid") {
				n++
			}
		}
		return n
	}

	for i := 0; i < 5; i++ {
		book.EmitSnapshot(SliceOrderBook{Symbol: book.Symbol, Time: time.Now()})
	}
	assert.Equal(t, 1, countInvalidLogs(), "repeated invalid snapshots must be logged at most once per interval")

	// valid snapshots and empty updates are never logged
	book.EmitSnapshot(validOrderBook(book.Symbol, time.Now()))
	book.EmitUpdate(SliceOrderBook{Symbol: book.Symbol, Time: time.Now()})
	assert.Equal(t, 1, countInvalidLogs())
}

func TestStreamBookMonitor_ReconnectIfStale(t *testing.T) {
	t.Run("fresh book does not reconnect", func(t *testing.T) {
		m, book, stream := newTestStreamBookMonitorWithStream()
		now := time.Now()
		book.EmitUpdate(validOrderBook(book.Symbol, now))

		assert.False(t, m.ReconnectIfStale(now.Add(time.Second)))
		assert.Equal(t, 0, stream.reconnectN)
	})

	t.Run("stale book reconnects, throttled by the cooldown", func(t *testing.T) {
		m, _, stream := newTestStreamBookMonitorWithStream()
		now := time.Now()

		assert.True(t, m.ReconnectIfStale(now), "a book that never received an event is stale")
		assert.Equal(t, 1, stream.reconnectN)

		// still stale while the stream resyncs, but within the cooldown
		assert.False(t, m.ReconnectIfStale(now.Add(30*time.Second)))
		assert.Equal(t, 1, stream.reconnectN)

		// still stale after the cooldown: reconnect again
		assert.True(t, m.ReconnectIfStale(now.Add(61*time.Second)))
		assert.Equal(t, 2, stream.reconnectN)
	})

	t.Run("book without a stream does not panic", func(t *testing.T) {
		m, _ := newTestStreamBookMonitor()
		assert.False(t, m.ReconnectIfStale(time.Now()))
	})
}

func gaugeValue(t *testing.T, g prometheus.Gauge) float64 {
	t.Helper()
	var metric dto.Metric
	if err := g.Write(&metric); err != nil {
		t.Fatalf("write gauge: %v", err)
	}
	return metric.GetGauge().GetValue()
}

type stubStrategyIDProvider struct{ id, instanceID string }

func (s stubStrategyIDProvider) ID() string         { return s.id }
func (s stubStrategyIDProvider) InstanceID() string { return s.instanceID }

func TestStreamBookMonitor_SetStrategy_labelsMetrics(t *testing.T) {
	m := &StreamBookMonitor{
		Enabled:           true,
		StaleThreshold:    Duration(5 * time.Second),
		ReconnectCooldown: Duration(time.Minute),
	}
	m.SetStrategy(stubStrategyIDProvider{id: "xmaker", instanceID: "xmaker:ETHUSDT-test"})

	book := NewStreamBook("ETHUSDT", ExchangeBinance)
	m.Bind(book)

	labels := prometheus.Labels{
		"strategy_type": "xmaker",
		"strategy_id":   "xmaker:ETHUSDT-test",
		"symbol":        "ETHUSDT",
		"exchange":      string(ExchangeBinance),
	}

	// no event observed yet: stale
	assert.True(t, m.IsStale(time.Now()))
	assert.Equal(t, 1.0, gaugeValue(t, streamBookStaleMetrics.With(labels)))

	book.EmitUpdate(validOrderBook("ETHUSDT", time.Now()))
	assert.Equal(t, 0.0, gaugeValue(t, streamBookStaleMetrics.With(labels)))
}

func TestStreamBookMonitor_withoutSetStrategy_usesEmptyLabels(t *testing.T) {
	m := &StreamBookMonitor{
		Enabled:           true,
		StaleThreshold:    Duration(5 * time.Second),
		ReconnectCooldown: Duration(time.Minute),
	}
	book := NewStreamBook("USDCUSDT", ExchangeBinance)
	assert.NotPanics(t, func() { m.Bind(book) })

	assert.True(t, m.IsStale(time.Now()))
	labels := prometheus.Labels{
		"strategy_type": "",
		"strategy_id":   "",
		"symbol":        "USDCUSDT",
		"exchange":      string(ExchangeBinance),
	}
	assert.Equal(t, 1.0, gaugeValue(t, streamBookStaleMetrics.With(labels)))
}
