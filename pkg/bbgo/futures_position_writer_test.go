package bbgo

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/types"
)

type fakePositionRiskQuerier struct {
	mu    sync.Mutex
	calls [][]string
	fails int

	// block, when set, holds every query until it is closed
	block chan struct{}

	called chan []string
}

func newFakePositionRiskQuerier() *fakePositionRiskQuerier {
	return &fakePositionRiskQuerier{called: make(chan []string, 100)}
}

func (q *fakePositionRiskQuerier) QueryPositionRisk(ctx context.Context, symbols ...string) ([]types.PositionRisk, error) {
	if q.block != nil {
		<-q.block
	}

	q.mu.Lock()
	q.calls = append(q.calls, symbols)
	fail := q.fails > 0
	if fail {
		q.fails--
	}
	q.mu.Unlock()

	q.called <- symbols
	if fail {
		return nil, errors.New("too many requests")
	}

	risks := make([]types.PositionRisk, 0, len(symbols))
	for _, symbol := range symbols {
		risks = append(risks, types.PositionRisk{Symbol: symbol})
	}
	return risks, nil
}

func (q *fakePositionRiskQuerier) Calls() [][]string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([][]string(nil), q.calls...)
}

type fakePositionRiskInserter struct {
	mu    sync.Mutex
	risks []types.PositionRisk
}

func (i *fakePositionRiskInserter) InsertPositionRisk(risk types.PositionRisk) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.risks = append(i.risks, risk)
	return nil
}

func (i *fakePositionRiskInserter) Symbols() []string {
	i.mu.Lock()
	defer i.mu.Unlock()

	var symbols []string
	for _, risk := range i.risks {
		symbols = append(symbols, risk.Symbol)
	}
	return symbols
}

func startTestFuturesPositionWriter(
	t *testing.T, quiet, maxWait time.Duration,
) (*futuresPositionWriter, *fakePositionRiskQuerier, *fakePositionRiskInserter) {
	querier := newFakePositionRiskQuerier()
	inserter := &fakePositionRiskInserter{}
	w := newFuturesPositionWriter(querier, inserter, quiet, maxWait, logrus.New())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return w, querier, inserter
}

func waitForQuery(t *testing.T, q *fakePositionRiskQuerier, timeout time.Duration) []string {
	t.Helper()
	select {
	case symbols := <-q.called:
		return symbols
	case <-time.After(timeout):
		t.Fatal("no position risk query")
		return nil
	}
}

func futuresTrade(symbol string) types.Trade {
	return types.Trade{Symbol: symbol, IsFutures: true}
}

func TestFuturesPositionWriter_QueriesOnceAfterABurst(t *testing.T) {
	quiet := 50 * time.Millisecond
	w, querier, inserter := startTestFuturesPositionWriter(t, quiet, time.Second)

	start := time.Now()
	var lastTrade time.Time
	for i := 0; i < 20; i++ {
		if i > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		w.Notify(futuresTrade("BTCUSDT"))
		w.Notify(futuresTrade("ETHUSDT"))
		lastTrade = time.Now()
	}

	symbols := waitForQuery(t, querier, time.Second)
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, symbols, "one query for every pending symbol")
	assert.GreaterOrEqual(t, time.Since(lastTrade), quiet, "queried only once the trades paused")
	assert.Less(t, time.Since(start), time.Second, "before maxWait")

	// nothing more is queried without a new trade
	time.Sleep(3 * quiet)
	assert.Len(t, querier.Calls(), 1)
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, inserter.Symbols())
}

func TestFuturesPositionWriter_MaxWaitBoundsANonStopStream(t *testing.T) {
	maxWait := 150 * time.Millisecond
	w, querier, _ := startTestFuturesPositionWriter(t, 50*time.Millisecond, maxWait)

	stop := make(chan struct{})
	defer close(stop)
	start := time.Now()
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				w.Notify(futuresTrade("BTCUSDT"))
			}
		}
	}()

	waitForQuery(t, querier, time.Second)
	elapsed := time.Since(start)
	assert.GreaterOrEqual(t, elapsed, maxWait)
	assert.Less(t, elapsed, 3*maxWait)
}

func TestFuturesPositionWriter_RetriesAFailedQuery(t *testing.T) {
	quiet := 30 * time.Millisecond
	w, querier, inserter := startTestFuturesPositionWriter(t, quiet, time.Second)
	querier.mu.Lock()
	querier.fails = 2
	querier.mu.Unlock()

	w.Notify(futuresTrade("BTCUSDT"))
	assert.Equal(t, []string{"BTCUSDT"}, waitForQuery(t, querier, time.Second))

	// a trade during the retry delay joins the retry
	w.Notify(futuresTrade("ETHUSDT"))

	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, waitForQuery(t, querier, time.Second), "first retry")
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, waitForQuery(t, querier, time.Second), "second retry")
	assert.Eventually(t, func() bool { return len(inserter.Symbols()) == 2 }, time.Second, 5*time.Millisecond)
	assert.Len(t, querier.Calls(), 3)
}

func TestFuturesPositionWriter_NotifyNeverBlocks(t *testing.T) {
	querier := newFakePositionRiskQuerier()
	querier.block = make(chan struct{})
	w := newFuturesPositionWriter(querier, &fakePositionRiskInserter{}, 10*time.Millisecond, 20*time.Millisecond, logrus.New())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		w.Run(ctx)
		close(done)
	}()

	w.Notify(futuresTrade("BTCUSDT"))
	time.Sleep(50 * time.Millisecond) // the writer is stuck in the query now

	notified := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			w.Notify(futuresTrade("BTCUSDT"))
		}
		close(notified)
	}()

	select {
	case <-notified:
	case <-time.After(time.Second):
		t.Fatal("Notify blocked while the writer was querying")
	}

	close(querier.block)
	cancel()
	<-done
}

func TestNewFuturesPositionWriter_Defaults(t *testing.T) {
	w := newFuturesPositionWriter(nil, nil, 0, 0, logrus.New())
	assert.Equal(t, 3*time.Second, w.quietPeriod)
	assert.Equal(t, 30*time.Second, w.maxWait)

	w = newFuturesPositionWriter(nil, nil, time.Minute, time.Second, logrus.New())
	require.Equal(t, time.Minute, w.maxWait, "maxWait is never below the quiet period")
}
