package max

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/max/maxapi"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/testutil"
	"github.com/c9s/bbgo/pkg/types"
)

// The tests in this file record raw websocket messages into the fixtures that
// maxapi's parser tests replay (one JSON message per line). They are skipped
// unless TEST_MAX_WS_RECORD=1 is set:
//
//	# public channels, no credentials needed
//	TEST_MAX_WS_RECORD=1 go test ./pkg/exchange/max -v -count 1 -run TestRecordStream_Public
//
//	# spot user data channels, places small orders: use a test account only.
//	# MAX_API_KEY, MAX_API_SECRET, MAX_API_BASE_URL and MAX_API_WS_URL must be set
//	TEST_MAX=1 TEST_MAX_WS_RECORD=1 go test ./pkg/exchange/max -v -count 1 -run TestRecordStream_Private
//
// Recordings are committed, so a private one is passed through messageSanitizer
// before it is saved. The snapshots of the committed fixture are also cut to
// three entries, do the same before committing a new one.
const (
	wsFixtureDir       = "maxapi/testdata/ws/"
	wsPrivateFixture   = "private_spot.jsonl"
	wsRecordBaseMarket = "BTCUSDT"
)

// accountFieldPattern matches the fields that identify the recorded account:
// ids (i, oi), group ids (gi), client order ids (ci), the sub-account (sa) and
// the balances (av, l, stk).
var accountFieldPattern = regexp.MustCompile(`"(i|oi|gi|ci|sa|av|l|stk)":("[^"]*"|\d+)`)

// messageSanitizer replaces the account specific values with made-up ones. The
// same id always gets the same replacement, so orders and trades still match.
type messageSanitizer struct {
	ids map[string]int
}

func (s *messageSanitizer) sanitize(msg []byte) []byte {
	return accountFieldPattern.ReplaceAllFunc(msg, func(field []byte) []byte {
		m := accountFieldPattern.FindSubmatch(field)
		key, value := string(m[1]), string(m[2])
		switch key {
		case "sa":
			value = `"main"`
		case "av":
			value = `"1000.12345678"`
		case "l":
			value = `"20.5"`
		case "stk":
			value = `"300.0"`
		default:
			id, ok := s.ids[value]
			if !ok {
				if s.ids == nil {
					s.ids = make(map[string]int)
				}
				id = 1001 + len(s.ids)
				s.ids[value] = id
			}
			if value[0] == '"' {
				value = fmt.Sprintf(`"id-%d"`, id)
			} else {
				value = fmt.Sprintf("%d", id)
			}
		}
		return fmt.Appendf(nil, `"%s":%s`, key, value)
	})
}

// TestPrivateFixtureIsSanitized fails when a raw recording is about to be committed.
func TestPrivateFixtureIsSanitized(t *testing.T) {
	data, err := os.ReadFile(wsFixtureDir + wsPrivateFixture)
	require.NoError(t, err)

	var s messageSanitizer
	require.Equal(t, string(s.sanitize(data)), string(data))
}

type messageRecorder struct {
	mu       sync.Mutex
	messages [][]byte
}

func (r *messageRecorder) add(msg []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, bytes.Clone(msg))
}

func (r *messageRecorder) save(t *testing.T, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	require.NotEmpty(t, r.messages, "nothing was recorded")

	f, err := os.Create(wsFixtureDir + name)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()

	w := bufio.NewWriter(f)
	for _, m := range r.messages {
		_, _ = w.Write(append(bytes.TrimSpace(m), '\n'))
	}
	require.NoError(t, w.Flush())
	t.Logf("recorded %d messages into %s", len(r.messages), f.Name())
}

func skipUnlessRecording(t *testing.T) {
	if os.Getenv("TEST_MAX_WS_RECORD") != "1" {
		t.Skip("set TEST_MAX_WS_RECORD=1 to record websocket fixtures")
	}
}

func TestRecordStream_Public(t *testing.T) {
	skipUnlessRecording(t)

	stream := NewStream(New("", "", ""))
	stream.SetPublicOnly()
	for _, symbol := range []string{wsRecordBaseMarket, "ETHUSDT", "USDTTWD"} {
		stream.Subscribe(types.BookChannel, symbol, types.SubscribeOptions{Depth: types.DepthLevel5})
		stream.Subscribe(types.MarketTradeChannel, symbol, types.SubscribeOptions{})
		stream.Subscribe(types.KLineChannel, symbol, types.SubscribeOptions{Interval: types.Interval1m})
	}

	var rec messageRecorder
	stream.OnRawMessage(rec.add)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	require.NoError(t, stream.Connect(ctx))
	time.Sleep(75 * time.Second) // long enough to see a 1m kline close

	// an invalid subscription and an unsubscription cover the control messages
	require.NoError(t, stream.Conn.WriteJSON(&maxapi.WebsocketCommand{
		Action:        "subscribe",
		Subscriptions: []maxapi.Subscription{{Channel: "book", Market: "nosuchmarket"}},
	}))
	require.NoError(t, stream.Conn.WriteJSON(&maxapi.WebsocketCommand{
		Action:        "unsubscribe",
		Subscriptions: []maxapi.Subscription{{Channel: "trade", Market: "btcusdt"}},
	}))
	time.Sleep(3 * time.Second)

	require.NoError(t, stream.Close())
	rec.save(t, "public.jsonl")
}

func TestRecordStream_Private(t *testing.T) {
	skipUnlessRecording(t)

	key, secret, ok := testutil.IntegrationTestConfigured(t, "MAX")
	if !ok {
		t.Skip("MAX api key is not configured")
	}
	if os.Getenv("MAX_API_BASE_URL") == "" || os.Getenv("MAX_API_WS_URL") == "" {
		t.Skip("MAX_API_BASE_URL and MAX_API_WS_URL must be set explicitly, this test places orders")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ex := New(key, secret, "")
	markets, err := ex.QueryMarkets(ctx)
	require.NoError(t, err)
	market, ok := markets[wsRecordBaseMarket]
	require.True(t, ok)
	ticker, err := ex.QueryTicker(ctx, market.Symbol)
	require.NoError(t, err)
	require.NoError(t, ticker.Validate())

	var rec messageRecorder
	stream := NewStream(ex)
	stream.OnRawMessage(rec.add)
	authC := make(chan struct{}, 1)
	stream.OnAuth(func() { authC <- struct{}{} })
	require.NoError(t, stream.Connect(ctx))
	select {
	case <-authC:
	case <-time.After(15 * time.Second):
		t.Fatal("timeout waiting for the authentication")
	}
	time.Sleep(3 * time.Second) // snapshots

	// a maker order that rests until it is canceled
	price := market.TruncatePrice(ticker.Buy.Mul(Number(0.9)))
	order, err := ex.SubmitOrder(ctx, types.SubmitOrder{
		Symbol: market.Symbol, Market: market, Side: types.SideTypeBuy, Type: types.OrderTypeLimitMaker,
		Price: price, Quantity: market.RoundUpQuantityByPrecision(Number(12.0).Div(price)),
	})
	require.NoError(t, err)
	time.Sleep(2 * time.Second)
	require.NoError(t, ex.CancelOrders(ctx, *order))
	time.Sleep(2 * time.Second)

	// a taker order for the trade updates
	_, err = ex.SubmitOrder(ctx, types.SubmitOrder{
		Symbol: market.Symbol, Market: market, Side: types.SideTypeBuy, Type: types.OrderTypeMarket,
		Quantity: market.RoundUpQuantityByPrecision(Number(12.0).Div(ticker.Sell)),
	})
	if err != nil {
		t.Logf("market order failed, no trade update is recorded: %v", err)
	}
	time.Sleep(5 * time.Second)

	require.NoError(t, stream.Close())

	var sanitizer messageSanitizer
	for i, m := range rec.messages {
		rec.messages[i] = sanitizer.sanitize(m)
	}
	rec.save(t, wsPrivateFixture)
}
