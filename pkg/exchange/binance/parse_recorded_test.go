package binance

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

// loadMessages reads a recorded fixture, one JSON message per line.
// See TestRecordStream_Public.
func loadMessages(t testing.TB, name string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(wsFixtureDir + name)
	require.NoError(t, err)
	messages := bytes.Split(bytes.TrimSpace(data), []byte("\n"))
	require.NotEmpty(t, messages)
	return messages
}

func parseAs[T any](t *testing.T, payload string) T {
	t.Helper()
	e, err := parseWebSocketEvent([]byte(payload))
	require.NoError(t, err)
	require.IsType(t, *new(T), e)
	return e.(T)
}

func checkRecordedKLine(t *testing.T, k KLine) {
	t.Helper()
	assert.Equal(t, "1m", k.Interval)
	assert.Equal(t, int64(59_999), k.EndTime-k.StartTime)
	assert.True(t, k.Low.Sign() > 0)
	assert.True(t, k.High.Compare(k.Low) >= 0)
	assert.True(t, k.Open.Sign() > 0)
	assert.True(t, k.Close.Sign() > 0)
}

// recordedResult counts the command responses, which have no event type.
const recordedResult = "result"

func TestParseWebSocketEvent_Recorded(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		futures bool
		counts  map[string]int
	}{
		{fixture: wsSpotFixture, counts: map[string]int{
			recordedResult: 1, EventTypeError: 1, EventTypeDepthUpdate: 15, EventTypePartialDepth: 15, EventTypeBookTicker: 15,
			EventTypeTrade: 15, EventTypeAggTrade: 15, EventTypeKLine: 14, "kline/closed": 1,
		}},
		{fixture: wsFuturesPublicFixture, futures: true, counts: map[string]int{
			recordedResult: 1, EventTypeError: 1, EventTypeDepthUpdate: 15, EventTypeBookTicker: 15,
		}},
		{fixture: wsFuturesMarketFixture, futures: true, counts: map[string]int{
			recordedResult: 1, EventTypeError: 1, EventTypeAggTrade: 15, EventTypeKLine: 16, "kline/closed": 1,
			"markPriceUpdate": 10, "indexPrice_kline": 15, "continuous_kline": 15,
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			counts := map[string]int{}
			for _, msg := range loadMessages(t, tc.fixture) {
				e, err := parseWebSocketEvent(msg)
				require.NoError(t, err, "message: %s", msg)

				var base EventBase
				switch e := e.(type) {
				case *ResultEvent:
					counts[recordedResult]++
					assert.Equal(t, 2, e.ID)
					continue

				case *ErrorEvent:
					counts[EventTypeError]++
					assert.Equal(t, 3, e.Id)
					require.NotNil(t, e.Error)
					assert.Equal(t, 2, e.Error.Code)
					assert.Contains(t, e.Error.Message, "NO_SUCH_METHOD")
					continue

				case *DepthEvent:
					base = e.EventBase
					assert.Equal(t, "BTCUSDT", e.Symbol)
					assert.NotZero(t, e.FirstUpdateID)
					assert.GreaterOrEqual(t, e.FinalUpdateID, e.FirstUpdateID)
					assert.Equal(t, tc.futures, e.PreviousUpdateID != 0)
					// every entry is kept, including the removed (zero volume) ones
					assert.Equal(t, bytes.Count(msg, []byte(`["`)), len(e.Bids)+len(e.Asks))
					for _, pv := range append(e.Bids, e.Asks...) {
						assert.True(t, pv.Price.Sign() > 0)
						assert.True(t, pv.Volume.Sign() >= 0)
					}

				case *PartialDepthEvent:
					base = e.EventBase
					assert.NotZero(t, e.LastUpdateId)
					assert.Len(t, e.Bids, 5)
					assert.Len(t, e.Asks, 5)

				case *BookTickerEvent:
					base = e.EventBase
					assert.NotZero(t, e.UpdateID)
					assert.Equal(t, "BTCUSDT", e.Symbol)
					assert.True(t, e.Sell.Compare(e.Buy) > 0)
					assert.True(t, e.BuySize.Sign() > 0)
					assert.True(t, e.SellSize.Sign() > 0)
					if !tc.futures {
						assert.True(t, e.Time.Time().IsZero(), "the spot book ticker has no event time")
						counts[e.Event]++
						continue
					}

				case *MarketTradeEvent:
					base = e.EventBase
					trade := e.Trade()
					assert.Equal(t, "BTCUSDT", trade.Symbol)
					assert.NotZero(t, trade.ID)
					assert.True(t, trade.Price.Sign() > 0)
					assert.True(t, trade.Quantity.Sign() > 0)

				case *AggTradeEvent:
					base = e.EventBase
					trade := e.Trade()
					assert.Equal(t, "BTCUSDT", trade.Symbol)
					assert.NotZero(t, trade.ID)
					assert.True(t, trade.Price.Sign() > 0)
					assert.True(t, trade.Quantity.Sign() > 0)

				case *KLineEvent:
					base = e.EventBase
					assert.Equal(t, "BTCUSDT", e.Symbol)
					assert.Equal(t, "BTCUSDT", e.KLine.Symbol)
					checkRecordedKLine(t, e.KLine)
					if e.KLine.Closed {
						counts["kline/closed"]++
					}

				case *MarkPriceUpdateEvent:
					base = e.EventBase
					assert.Equal(t, "BTCUSDT", e.Symbol)
					assert.True(t, e.MarkPrice.Sign() > 0)
					assert.True(t, e.IndexPrice.Sign() > 0)
					assert.NotZero(t, e.NextFundingTime)

				case *IndexPriceKLineEvent:
					base = e.EventBase
					assert.Equal(t, "BTCUSDT", e.Symbol)
					checkRecordedKLine(t, e.KLine)

				case *ContinuousKLineEvent:
					base = e.EventBase
					assert.Equal(t, "BTCUSDT", e.Symbol)
					assert.Equal(t, "PERPETUAL", e.CT)
					checkRecordedKLine(t, e.KLine)

				default:
					t.Fatalf("unexpected event type %T", e)
				}

				counts[base.Event]++
				assert.False(t, base.Time.Time().IsZero(), "message: %s", msg)
			}

			assert.Equal(t, tc.counts, counts)
		})
	}
}

// These events only show up on user data streams (or rarely), so the payloads
// come from the Binance API documents.
func TestParseWebSocketEvent_EventTypes(t *testing.T) {
	for _, tc := range []struct {
		payload  string
		expected any
	}{
		{`{"e":"balanceUpdate","E":1573200697110,"a":"BTC","d":"100.00000000","T":1573200697068}`, &BalanceUpdateEvent{}},
		{`{"e":"listenKeyExpired","E":1736996475556,"listenKey":"xxx"}`, &ListenKeyExpired{}},
		{`{"e":"forceOrder","E":1568014460893,"o":{"s":"BTCUSDT","S":"SELL","o":"LIMIT","f":"IOC","q":"0.014","p":"9910","ap":"9910","X":"FILLED","l":"0.014","z":"0.014","T":1568014460893}}`, &ForceOrderEvent{}},
		{`{"e":"ACCOUNT_CONFIG_UPDATE","E":1611646737479,"T":1611646737476,"ac":{"s":"BTCUSDT","l":25}}`, &AccountConfigUpdateEvent{}},
		{`{"e":"MARGIN_CALL","E":1587727187525,"cw":"3.16812045","p":[{"s":"ETHUSDT","ps":"LONG","pa":"1.327","mt":"CROSSED","iw":"0","mp":"187.17127","up":"-1.166074","mm":"1.614445"}]}`, &MarginCallEvent{}},
		{`{"e":"ALGO_UPDATE","T":1750515742297,"E":1750515742303,"o":{"caid":"Q5xaq5EGKgXXa0fD7fs0Ip","aid":2148719,"at":"CONDITIONAL","o":"TAKE_PROFIT","s":"BNBUSDT","S":"SELL","ps":"BOTH","f":"GTC","q":"0.01","X":"CANCELED","ai":"","tp":"750","p":"750","V":"EXPIRE_MAKER","wt":"CONTRACT_PRICE","pm":"NONE","cp":false,"pP":false,"R":false,"tt":0,"gtd":0}}`, &AlgoOrderUpdateEvent{}},
	} {
		e, err := parseWebSocketEvent([]byte(tc.payload))
		require.NoError(t, err, "payload: %s", tc.payload)
		assert.IsType(t, tc.expected, e)
	}
}

func TestParseWebSocketEvent_EventWrapper(t *testing.T) {
	// the websocket API wraps the user data events
	update := parseAs[*BalanceUpdateEvent](t, `{"subscriptionId":0,"event":{"e":"balanceUpdate","E":1573200697110,"a":"BTC","d":"100.5","T":1573200697068}}`)
	assert.Equal(t, "balanceUpdate", update.Event)
	assert.Equal(t, int64(1573200697110), update.Time.Time().UnixMilli())
	assert.Equal(t, "BTC", update.Asset)
	assert.Equal(t, testhelper.Number("100.5"), update.Delta)

	shutdown := parseAs[*ServerShutdownEvent](t, `{"event":{"e":"serverShutdown","E":1770123456789}}`)
	assert.Equal(t, int64(1770123456789), shutdown.Time.Time().UnixMilli())
}

func TestParseWebSocketEvent_Responses(t *testing.T) {
	login := parseAs[*ResultEvent](t, `{"id":1,"status":200,"result":{"authorizedSince":1746456891079,"serverTime":1746456891153},"rateLimits":[{"rateLimitType":"REQUEST_WEIGHT","interval":"MINUTE","intervalNum":1,"limit":6000,"count":14}]}`)
	assert.Equal(t, 1, login.ID)

	failure := parseAs[*ErrorEvent](t, `{"id":2,"status":400,"error":{"code":-1022,"msg":"Signature for this request is not valid."},"rateLimits":[]}`)
	assert.Equal(t, 2, failure.Id)
	assert.Equal(t, 400, failure.Status)
	require.NotNil(t, failure.Error)
	assert.Equal(t, -1022, failure.Error.Code)

	// the server answers a request it cannot decode without an id
	noID := parseAs[*ErrorEvent](t, `{"error":{"code":3,"msg":"Invalid JSON"},"id":null}`)
	assert.Zero(t, noID.Id)
}

func TestParseWebSocketEvent_DepthUpdate(t *testing.T) {
	depth := parseAs[*DepthEvent](t, `{"e":"depthUpdate","E":1672515782136,"T":1672515782130,"s":"BNBBTC","U":157,"u":160,"pu":149,"b":[["0.0024","10"],["0.0023","0"]],"a":[["0.0026","100"]]}`)
	assert.Equal(t, "depthUpdate", depth.Event)
	assert.Equal(t, int64(1672515782136), depth.Time.Time().UnixMilli())
	assert.Equal(t, "BNBBTC", depth.Symbol)
	assert.Equal(t, int64(157), depth.FirstUpdateID)
	assert.Equal(t, int64(160), depth.FinalUpdateID)
	assert.Equal(t, int64(149), depth.PreviousUpdateID)
	assert.Equal(t, types.PriceVolumeSlice{
		{Price: testhelper.Number("0.0024"), Volume: testhelper.Number("10")},
		{Price: testhelper.Number("0.0023"), Volume: testhelper.Number("0")},
	}, depth.Bids)
	assert.Equal(t, types.PriceVolumeSlice{{Price: testhelper.Number("0.0026"), Volume: testhelper.Number("100")}}, depth.Asks)

	empty := parseAs[*DepthEvent](t, `{"e":"depthUpdate","E":1672515782136,"s":"BNBBTC","U":157,"u":160,"b":[],"a":[]}`)
	assert.Empty(t, empty.Bids)
	assert.Empty(t, empty.Asks)
}

func TestParseWebSocketEvent_Errors(t *testing.T) {
	for name, payload := range map[string]string{
		"empty":                ``,
		"not json":             `hello`,
		"truncated":            `{"e":"trade","E":1`,
		"not an object":        `[1,2,3]`,
		"unknown event":        `{"e":"noSuchEvent","E":1573200697110}`,
		"no event and no id":   `{"result":null}`,
		"short depth entry":    `{"e":"depthUpdate","E":1,"s":"BNBBTC","U":1,"u":2,"b":[["0.0024"]],"a":[]}`,
		"invalid depth price":  `{"e":"depthUpdate","E":1,"s":"BNBBTC","U":1,"u":2,"b":[["abc","1"]],"a":[]}`,
		"wrong type of field":  `{"e":"trade","E":1573200697110,"s":"BNBBTC","t":"abc"}`,
		"wrong type of events": `{"e":"kline","E":1573200697110,"k":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseWebSocketEvent([]byte(payload))
			assert.Error(t, err)
		})
	}
}

func BenchmarkParseWebSocketEvent(b *testing.B) {
	byType := map[string][][]byte{}
	for _, fixture := range []string{wsSpotFixture, wsFuturesPublicFixture} {
		for _, msg := range loadMessages(b, fixture) {
			e, err := parseWebSocketEvent(msg)
			require.NoError(b, err)
			switch e.(type) {
			case *DepthEvent:
				byType["depth"] = append(byType["depth"], msg)
			case *BookTickerEvent:
				byType["bookTicker"] = append(byType["bookTicker"], msg)
			case *AggTradeEvent, *MarketTradeEvent:
				byType["trade"] = append(byType["trade"], msg)
			case *KLineEvent:
				byType["kline"] = append(byType["kline"], msg)
			}
		}
	}

	for _, name := range []string{"bookTicker", "trade", "kline", "depth"} {
		messages := byType[name]
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if _, err := parseWebSocketEvent(messages[i%len(messages)]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
