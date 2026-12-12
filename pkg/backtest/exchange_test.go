package backtest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
)

// klineQueryRecorder records the exchange each kline query is made with.
type klineQueryRecorder struct {
	service.BackTestable
	exchanges []types.Exchange
}

func (r *klineQueryRecorder) QueryKLinesForward(
	ex types.Exchange, symbol string, interval types.Interval, startTime time.Time, limit int,
) ([]types.KLine, error) {
	r.exchanges = append(r.exchanges, ex)
	return nil, nil
}

func (r *klineQueryRecorder) QueryKLinesBackward(
	ex types.Exchange, symbol string, interval types.Interval, endTime time.Time, limit int,
) ([]types.KLine, error) {
	r.exchanges = append(r.exchanges, ex)
	return nil, nil
}

type futuresSourceExchange struct {
	types.Exchange
	types.FuturesSettings
}

// the kline table depends on the futures setting, which only the source exchange carries
func TestExchange_QueryKLines_usesSourceExchange(t *testing.T) {
	source := &futuresSourceExchange{}
	source.UseFutures()
	recorder := &klineQueryRecorder{}
	e := &Exchange{publicExchange: source, srv: recorder}

	now := time.Date(2021, 7, 1, 0, 0, 0, 0, time.UTC)
	_, err := e.QueryKLines(context.Background(), "BTCUSDT", types.Interval1m, types.KLineQueryOptions{StartTime: &now})
	assert.NoError(t, err)
	_, err = e.QueryKLines(context.Background(), "BTCUSDT", types.Interval1m, types.KLineQueryOptions{EndTime: &now})
	assert.NoError(t, err)

	// the matching engine looks up its first price the same way; no kline comes back, so it reports an error
	m := &SimplePriceMatching{Symbol: "BTCUSDT"}
	assert.Error(t, m.Prepare(recorder, e, now))

	if assert.Len(t, recorder.exchanges, 3) {
		for _, ex := range recorder.exchanges {
			futuresExchange, ok := ex.(types.FuturesExchange)
			if assert.True(t, ok, "the queried exchange must expose its futures setting") {
				assert.True(t, futuresExchange.GetFuturesSettings().IsFutures)
			}
		}
	}

	_, err = e.QueryKLines(context.Background(), "BTCUSDT", types.Interval1m, types.KLineQueryOptions{})
	assert.Error(t, err)

	// a spot source exchange is passed through as it is
	spot := &struct{ types.Exchange }{}
	recorder = &klineQueryRecorder{}
	e = &Exchange{publicExchange: spot, srv: recorder}
	_, err = e.QueryKLines(context.Background(), "BTCUSDT", types.Interval1m, types.KLineQueryOptions{StartTime: &now})
	assert.NoError(t, err)
	_, err = e.QueryKLines(context.Background(), "BTCUSDT", types.Interval1m, types.KLineQueryOptions{EndTime: &now})
	assert.NoError(t, err)
	assert.Error(t, (&SimplePriceMatching{Symbol: "BTCUSDT"}).Prepare(recorder, e, now))
	if assert.Len(t, recorder.exchanges, 3) {
		for _, ex := range recorder.exchanges {
			assert.Same(t, spot, ex)
		}
	}
}
