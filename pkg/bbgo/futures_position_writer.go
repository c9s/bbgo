package bbgo

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/types"
)

const (
	defaultFuturesPositionQuietPeriod = 3 * time.Second
	defaultFuturesPositionMaxWait     = 30 * time.Second
)

// positionRiskQuerier queries the position risks of a futures exchange.
type positionRiskQuerier interface {
	QueryPositionRisk(ctx context.Context, symbol ...string) ([]types.PositionRisk, error)
}

// positionRiskInserter stores position risks.
type positionRiskInserter interface {
	InsertPositionRisk(risk types.PositionRisk) error
}

// futuresPositionWriter stores the position risks of a futures session after
// its trades, without querying the exchange on every trade.
//
// A trade only marks its symbol pending. The writer queries the position
// risks of the pending symbols, in one call, once no trade has arrived for
// quietPeriod, so that a burst of trades costs one query and the stored
// position is the one after the burst. maxWait bounds how long a stream of
// trades that never pauses can delay the query. A failed query is retried,
// with a delay that doubles from quietPeriod up to maxWait.
type futuresPositionWriter struct {
	querier  positionRiskQuerier
	inserter positionRiskInserter
	logger   logrus.FieldLogger

	quietPeriod time.Duration
	maxWait     time.Duration

	mu      sync.Mutex
	pending map[string]struct{}

	// kick wakes the writer up; its capacity is one, so that a trade never
	// waits for the writer.
	kick chan struct{}
}

func newFuturesPositionWriter(
	querier positionRiskQuerier, inserter positionRiskInserter, quietPeriod, maxWait time.Duration, logger logrus.FieldLogger,
) *futuresPositionWriter {
	if quietPeriod <= 0 {
		quietPeriod = defaultFuturesPositionQuietPeriod
	}
	if maxWait <= 0 {
		maxWait = defaultFuturesPositionMaxWait
	}
	if maxWait < quietPeriod {
		maxWait = quietPeriod
	}

	return &futuresPositionWriter{
		querier:     querier,
		inserter:    inserter,
		logger:      logger,
		quietPeriod: quietPeriod,
		maxWait:     maxWait,
		pending:     make(map[string]struct{}),
		kick:        make(chan struct{}, 1),
	}
}

// Notify marks the trade's symbol pending. It never blocks.
func (w *futuresPositionWriter) Notify(trade types.Trade) {
	w.mu.Lock()
	w.pending[trade.Symbol] = struct{}{}
	w.mu.Unlock()

	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run writes the position risks of the pending symbols until ctx is done.
func (w *futuresPositionWriter) Run(ctx context.Context) {
	// quiet fires once no trade has arrived for quietPeriod, deadline once
	// maxWait has passed since the first trade of a burst, and retry when a
	// failed query is due again; a nil channel never fires
	var quiet, deadline, retry <-chan time.Time
	backoff := w.quietPeriod

	write := func() {
		quiet, deadline = nil, nil
		if err := w.write(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}

			w.logger.WithError(err).Warnf("unable to write the futures position risks, retrying in %s", backoff)
			retry = time.After(backoff)
			backoff = min(backoff*2, w.maxWait)
			return
		}

		retry = nil
		backoff = w.quietPeriod
	}

	for {
		select {
		case <-ctx.Done():
			return

		case <-w.kick:
			// a pending retry writes the new symbols too
			if retry != nil {
				continue
			}

			quiet = time.After(w.quietPeriod)
			if deadline == nil {
				deadline = time.After(w.maxWait)
			}

		case <-quiet:
			write()

		case <-deadline:
			write()

		case <-retry:
			retry = nil
			write()
		}
	}
}

// write queries and stores the position risks of the pending symbols. The
// symbols go back to pending when it fails.
func (w *futuresPositionWriter) write(ctx context.Context) error {
	w.mu.Lock()
	symbols := make([]string, 0, len(w.pending))
	for symbol := range w.pending {
		symbols = append(symbols, symbol)
	}
	clear(w.pending)
	w.mu.Unlock()

	if len(symbols) == 0 {
		return nil
	}
	sort.Strings(symbols)

	err := w.queryAndInsert(ctx, symbols)
	if err != nil {
		w.mu.Lock()
		for _, symbol := range symbols {
			w.pending[symbol] = struct{}{}
		}
		w.mu.Unlock()
	}
	return err
}

func (w *futuresPositionWriter) queryAndInsert(ctx context.Context, symbols []string) error {
	risks, err := w.querier.QueryPositionRisk(ctx, symbols...)
	if err != nil {
		return fmt.Errorf("unable to query the %v position risks: %w", symbols, err)
	}

	now := types.MillisecondTimestamp(time.Now())
	for _, risk := range risks {
		risk.UpdateTime = now
		if err := w.inserter.InsertPositionRisk(risk); err != nil {
			return fmt.Errorf("unable to insert the %s position risk: %w", risk.Symbol, err)
		}
	}
	return nil
}
