package binance

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/types"
)

const (
	wsFixtureDir           = "testdata/ws/"
	wsSpotFixture          = "spot.jsonl"
	wsFuturesPublicFixture = "futures_public.jsonl"
	wsFuturesMarketFixture = "futures_market.jsonl"
)

// messageRecorder keeps the first messages of each event type, so that a busy
// channel does not blow up the size of the fixture.
type messageRecorder struct {
	limit int

	mu       sync.Mutex
	counts   map[string]int
	messages [][]byte
}

func (r *messageRecorder) add(msg []byte) {
	kind := "unparsed"
	if e, err := parseWebSocketEvent(msg); err == nil {
		kind = fmt.Sprintf("%T", e)
		if k, ok := e.(*KLineEvent); ok && k.KLine.Closed {
			kind += "/closed"
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts[kind]++
	if r.counts[kind] <= r.limit {
		r.messages = append(r.messages, append(bytes.TrimSpace(bytes.Clone(msg)), '\n'))
	}
}

func (r *messageRecorder) save(t *testing.T, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	require.NotEmpty(t, r.messages, "nothing was recorded")
	require.NoError(t, os.WriteFile(wsFixtureDir+name, bytes.Join(r.messages, nil), 0o600))
	t.Logf("received %v, saved %d messages into %s", r.counts, len(r.messages), name)
}

// TestRecordStream_Public records raw market data messages into the fixtures
// that the parser tests replay (one JSON message per line). It only uses public
// channels, so it needs no credentials and records nothing about an account:
//
//	TEST_BINANCE_WS_RECORD=1 go test ./pkg/exchange/binance -v -count 1 -run TestRecordStream_Public
func TestRecordStream_Public(t *testing.T) {
	if os.Getenv("TEST_BINANCE_WS_RECORD") != "1" {
		t.Skip("set TEST_BINANCE_WS_RECORD=1 to record websocket fixtures")
	}

	const btc, eth = "BTCUSDT", "ETHUSDT"
	type sub struct {
		channel types.Channel
		symbol  string
		options types.SubscribeOptions
	}
	oneMinute := types.SubscribeOptions{Interval: types.Interval1m}

	for _, tc := range []struct {
		fixture string
		futures bool
		subs    []sub
	}{
		{fixture: wsSpotFixture, subs: []sub{
			{types.BookChannel, btc, types.SubscribeOptions{}},
			{types.BookChannel, eth, types.SubscribeOptions{Depth: types.DepthLevel5}},
			{types.BookTickerChannel, btc, types.SubscribeOptions{}},
			{types.MarketTradeChannel, btc, types.SubscribeOptions{}},
			{types.AggTradeChannel, btc, types.SubscribeOptions{}},
			{types.KLineChannel, btc, oneMinute},
		}},
		{fixture: wsFuturesPublicFixture, futures: true, subs: []sub{
			{types.BookChannel, btc, types.SubscribeOptions{}},
			{types.BookTickerChannel, btc, types.SubscribeOptions{}},
		}},
		{fixture: wsFuturesMarketFixture, futures: true, subs: []sub{
			{types.AggTradeChannel, btc, types.SubscribeOptions{}},
			{types.KLineChannel, btc, oneMinute},
			{types.MarkPriceChannel, btc, types.SubscribeOptions{}},
			{types.IndexPriceKLineChannel, btc, oneMinute},
			{"continuousKline_1m", "BTCUSDT_PERPETUAL", types.SubscribeOptions{}},
			{types.ForceOrderChannel, btc, types.SubscribeOptions{}},
			{types.ForceOrderChannel, eth, types.SubscribeOptions{}},
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			ex := New("", "", "")
			if tc.futures {
				ex.UseFutures()
			}
			stream := ex.NewStream().(*Stream)
			stream.SetPublicOnly()
			for _, s := range tc.subs {
				stream.Subscribe(s.channel, s.symbol, s.options)
			}

			rec := &messageRecorder{limit: 15, counts: map[string]int{}}
			stream.OnRawMessage(rec.add)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			require.NoError(t, stream.Connect(ctx))

			// wait until a 1m kline is closed
			now := time.Now()
			time.Sleep(now.Add(10 * time.Second).Truncate(time.Minute).Add(time.Minute + 3*time.Second).Sub(now))

			// an invalid method covers the error response, the server may disconnect after it
			require.NoError(t, stream.Conn.WriteJSON(&WebSocketCommand{ID: 3, Method: "NO_SUCH_METHOD"}))
			time.Sleep(2 * time.Second)

			rec.save(t, tc.fixture)
			_ = stream.Close()
		})
	}
}
