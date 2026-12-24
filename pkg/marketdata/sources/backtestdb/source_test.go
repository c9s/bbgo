package backtestdb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
)

// namedExchange is the part of types.Exchange a BackTestable looks at to pick
// the kline table. Anything else panics through the nil embedded interface.
type namedExchange struct {
	types.Exchange
	name types.ExchangeName
}

func (e *namedExchange) Name() types.ExchangeName { return e.name }

// stubService records the QueryKLinesCh call and replays canned results.
type stubService struct {
	service.BackTestable

	klines []types.KLine
	err    error
	nilErr bool

	since, until time.Time
	symbols      []string
	intervals    []types.Interval

	// done is closed when the producer goroutine exits
	done chan struct{}
}

func (s *stubService) QueryKLinesCh(
	since, until time.Time, _ types.Exchange, symbols []string, intervals []types.Interval,
) (chan types.KLine, chan error) {
	s.since, s.until, s.symbols, s.intervals = since, until, symbols, intervals
	s.done = make(chan struct{})

	// unbuffered, like a consumer that has to keep up with the producer
	klineC := make(chan types.KLine)
	var errC chan error
	if !s.nilErr {
		errC = make(chan error, 1)
	}

	go func() {
		defer close(s.done)
		for _, k := range s.klines {
			klineC <- k
		}
		close(klineC)

		if errC != nil {
			if s.err != nil {
				errC <- s.err
			}
			close(errC)
		}
	}()

	return klineC, errC
}

var (
	t0    = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	since = t0
	until = t0.Add(2 * time.Hour)
)

func kline(symbol string, interval types.Interval, start time.Time) types.KLine {
	return types.KLine{
		Exchange:  types.ExchangeBinance,
		Symbol:    symbol,
		Interval:  interval,
		StartTime: types.Time(start),
		EndTime:   types.Time(start.Add(interval.Duration() - time.Millisecond)),
		Open:      fixedpoint.NewFromInt(100),
		High:      fixedpoint.NewFromInt(101),
		Low:       fixedpoint.NewFromInt(99),
		Close:     fixedpoint.NewFromInt(100),
		Closed:    true,
	}
}

func klineSub(symbol string, interval types.Interval) types.Subscription {
	return types.Subscription{
		Symbol:  symbol,
		Channel: types.KLineChannel,
		Options: types.SubscribeOptions{Interval: interval},
	}
}

func request(subs ...types.Subscription) marketdata.Request {
	return marketdata.Request{Since: since, Until: until, Subscriptions: subs}
}

func drain(t *testing.T, c marketdata.Cursor) []marketdata.Event {
	t.Helper()
	var out []marketdata.Event
	for c.Next() {
		out = append(out, *c.Event().Clone())
	}
	return out
}

func TestSource_Open_QueriesLikeTheEngine(t *testing.T) {
	srv := &stubService{
		klines: []types.KLine{
			kline("BTCUSDT", types.Interval1m, t0),
			kline("BTCUSDT", types.Interval1h, t0),
		},
	}
	src := New("", srv, &namedExchange{name: types.ExchangeBinance})
	assert.Equal(t, "backtestdb:binance", src.Name())

	cur, err := src.Open(context.Background(), request(
		klineSub("BTCUSDT", types.Interval1m),
		klineSub("ETHUSDT", types.Interval1h),
		klineSub("BTCUSDT", types.Interval1h),
		// not a kline: ignored
		types.Subscription{Symbol: "BTCUSDT", Channel: types.BookChannel},
	))
	require.NoError(t, err)
	defer cur.Close()

	events := drain(t, cur)
	require.NoError(t, cur.Err())

	// the same single cross-product query the engine has always made, with the
	// bounds passed through unchanged
	assert.Equal(t, since, srv.since)
	assert.Equal(t, until, srv.until)
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, srv.symbols)
	assert.Equal(t, []types.Interval{types.Interval1m, types.Interval1h}, srv.intervals)

	require.Len(t, events, 2)
	for i, ev := range events {
		k := srv.klines[i]
		assert.Equal(t, marketdata.EventTypeKLine, ev.Type)
		assert.Equal(t, types.ExchangeBinance, ev.Exchange)
		assert.Equal(t, "BTCUSDT", ev.Symbol)
		assert.Equal(t, k.EndTime.Time().UnixNano(), ev.Key.TimeNs, "a kline happens at its close")
		assert.Equal(t, marketdata.KLineRank(k.Interval), ev.Key.Rank)
		assert.Equal(t, k, *ev.KLine)
	}
}

func TestSource_Open_Rejects(t *testing.T) {
	src := New("db", &stubService{}, &namedExchange{name: types.ExchangeBinance})

	t.Run("no kline subscription", func(t *testing.T) {
		_, err := src.Open(context.Background(), request(types.Subscription{Symbol: "BTCUSDT", Channel: types.BookChannel}))
		var unsupported *marketdata.UnsupportedError
		assert.ErrorAs(t, err, &unsupported)
	})

	t.Run("kline without interval", func(t *testing.T) {
		_, err := src.Open(context.Background(), request(klineSub("BTCUSDT", "")))
		var unsupported *marketdata.UnsupportedError
		assert.ErrorAs(t, err, &unsupported)
	})

	t.Run("invalid range", func(t *testing.T) {
		_, err := src.Open(context.Background(), marketdata.Request{
			Since: until, Until: since, Subscriptions: []types.Subscription{klineSub("BTCUSDT", types.Interval1m)},
		})
		assert.Error(t, err)
	})
}

func TestCursor_ReportsQueryError(t *testing.T) {
	boom := errors.New("database is locked")
	srv := &stubService{klines: []types.KLine{kline("BTCUSDT", types.Interval1m, t0)}, err: boom}
	src := New("db", srv, &namedExchange{name: types.ExchangeBinance})

	cur, err := src.Open(context.Background(), request(klineSub("BTCUSDT", types.Interval1m)))
	require.NoError(t, err)
	defer cur.Close()

	events := drain(t, cur)
	assert.Len(t, events, 1, "klines before the error are still delivered")
	assert.ErrorIs(t, cur.Err(), boom)
	assert.False(t, cur.Next(), "a finished cursor stays finished")
}

func TestCursor_NilErrorChannel(t *testing.T) {
	// the legacy CSV service returns a nil error channel; reading it would block
	srv := &stubService{klines: []types.KLine{kline("BTCUSDT", types.Interval1m, t0)}, nilErr: true}
	src := New("db", srv, &namedExchange{name: types.ExchangeBinance})

	cur, err := src.Open(context.Background(), request(klineSub("BTCUSDT", types.Interval1m)))
	require.NoError(t, err)

	finished := make(chan []marketdata.Event)
	go func() { finished <- drain(t, cur) }()

	select {
	case events := <-finished:
		assert.Len(t, events, 1)
		assert.NoError(t, cur.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("cursor blocked on a nil error channel")
	}
	assert.NoError(t, cur.Close())
}

func TestCursor_ContextCancel(t *testing.T) {
	srv := &stubService{klines: []types.KLine{
		kline("BTCUSDT", types.Interval1m, t0),
		kline("BTCUSDT", types.Interval1m, t0.Add(time.Minute)),
	}}
	src := New("db", srv, &namedExchange{name: types.ExchangeBinance})

	ctx, cancel := context.WithCancel(context.Background())
	cur, err := src.Open(ctx, request(klineSub("BTCUSDT", types.Interval1m)))
	require.NoError(t, err)

	require.True(t, cur.Next())
	cancel()
	assert.False(t, cur.Next())
	assert.ErrorIs(t, cur.Err(), context.Canceled)

	require.NoError(t, cur.Close())
	select {
	case <-srv.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not release the producer")
	}
}

func TestCursor_CloseEarlyReleasesProducer(t *testing.T) {
	var klines []types.KLine
	for i := 0; i < 100; i++ {
		klines = append(klines, kline("BTCUSDT", types.Interval1m, t0.Add(time.Duration(i)*time.Minute)))
	}
	srv := &stubService{klines: klines}
	src := New("db", srv, &namedExchange{name: types.ExchangeBinance})

	cur, err := src.Open(context.Background(), request(klineSub("BTCUSDT", types.Interval1m)))
	require.NoError(t, err)
	require.True(t, cur.Next())
	require.NoError(t, cur.Close())
	assert.False(t, cur.Next())

	select {
	case <-srv.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the producer is still blocked after Close")
	}
}

// TestSource_SQLiteOrderMatchesOrderKey runs against a real BacktestService and
// checks the property the whole bridge rests on: the order the store returns
// klines in is the OrderKey order, so the merge needs no re-sorting and a
// single source replays exactly the sequence the engine used to read.
func TestSource_SQLiteOrderMatchesOrderKey(t *testing.T) {
	db := service.NewDatabaseService("sqlite3", filepath.Join(t.TempDir(), "backtest.sqlite3"))
	require.NoError(t, db.Connect())
	t.Cleanup(func() { _ = db.DB.Close() })
	require.NoError(t, db.Upgrade(context.Background()))

	ex := &namedExchange{name: types.ExchangeBinance}
	srv := service.NewBacktestService(db.DB)

	var klines []types.KLine
	for _, interval := range []types.Interval{types.Interval1h, types.Interval1m, types.Interval5m} {
		for start := t0; start.Before(until); start = start.Add(interval.Duration()) {
			klines = append(klines, kline("BTCUSDT", interval, start), kline("ETHUSDT", interval, start))
		}
	}
	require.NoError(t, srv.BatchInsert(klines, ex))

	subs := []types.Subscription{
		klineSub("BTCUSDT", types.Interval1m),
		klineSub("BTCUSDT", types.Interval5m),
		klineSub("ETHUSDT", types.Interval1h),
	}

	cur, err := New("db", srv, ex).Open(context.Background(), request(subs...))
	require.NoError(t, err)
	defer cur.Close()

	validated := marketdata.Validate(cur, "db")
	events := drain(t, validated)
	require.NoError(t, validated.Err(), "the store order must be non-decreasing in OrderKey")
	assert.Len(t, events, len(klines))

	// and it is exactly what QueryKLinesCh hands the engine
	klineC, errC := srv.QueryKLinesCh(since, until, ex,
		[]string{"BTCUSDT", "ETHUSDT"},
		[]types.Interval{types.Interval1m, types.Interval5m, types.Interval1h})
	var direct []types.KLine
	for k := range klineC {
		direct = append(direct, k)
	}
	require.NoError(t, <-errC)

	require.Len(t, events, len(direct))
	for i := range direct {
		assert.Equal(t, direct[i].Symbol, events[i].KLine.Symbol)
		assert.Equal(t, direct[i].Interval, events[i].KLine.Interval)
		assert.Equal(t, direct[i].StartTime.Time().UnixMilli(), events[i].KLine.StartTime.Time().UnixMilli())
	}
}
