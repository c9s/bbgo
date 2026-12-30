package maxapi

import (
	"bufio"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/c9s/bbgo/pkg/testing/testhelper"
)

// loadMessages reads a recorded fixture, one JSON message per line.
// See TestRecordStream_Public and TestRecordStream_Private in pkg/exchange/max.
func loadMessages(t testing.TB, name string) (messages [][]byte) {
	f, err := os.Open("testdata/ws/" + name)
	require.NoError(t, err)
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 1024*1024)
	for scanner.Scan() {
		messages = append(messages, []byte(scanner.Text()))
	}
	require.NoError(t, scanner.Err())
	require.NotEmpty(t, messages)
	return messages
}

func parseAs[T any](t *testing.T, payload string) T {
	t.Helper()
	e, err := ParseMessage([]byte(payload))
	require.NoError(t, err)
	require.IsType(t, *new(T), e)
	return e.(T)
}

func TestParseMessage_RecordedPublic(t *testing.T) {
	counts := map[string]int{}
	for _, msg := range loadMessages(t, "public.jsonl") {
		e, err := ParseMessage(msg)
		require.NoError(t, err, "message: %s", msg)

		switch e := e.(type) {
		case *BookEvent:
			counts[e.Channel+"/"+e.Event]++
			assert.Equal(t, "book", e.Channel)
			assert.NotEmpty(t, e.Market)
			assert.NotZero(t, e.Timestamp)
			assert.NotZero(t, e.FirstUpdateID)
			assert.GreaterOrEqual(t, e.LastUpdateID, e.FirstUpdateID)
			assert.NotZero(t, e.Version)
			assert.NotZero(t, len(e.Bids)+len(e.Asks), "message: %s", msg)
			for _, pv := range append(e.Bids, e.Asks...) {
				assert.True(t, pv.Price.Sign() > 0, "message: %s", msg)
				assert.True(t, pv.Volume.Sign() >= 0, "message: %s", msg)
			}

		case *PublicTradeEvent:
			counts[e.Channel+"/"+e.Event]++
			assert.Equal(t, "trade", e.Channel)
			assert.NotEmpty(t, e.Market)
			assert.NotZero(t, e.Timestamp)
			assert.NotEmpty(t, e.Trades)
			for _, trade := range e.Trades {
				assert.NotZero(t, trade.Timestamp)
				assert.NotEmpty(t, trade.Price)
				assert.NotEmpty(t, trade.Volume)
				assert.Contains(t, []string{"up", "down"}, trade.Trend)
			}

		case *KLineEvent:
			counts[e.Channel+"/"+e.Event]++
			k := e.KLine.KLine()
			assert.Equal(t, "1m", k.Interval.String())
			assert.Equal(t, int64(59_999), k.EndTime.Time().Sub(k.StartTime.Time()).Milliseconds())
			assert.True(t, k.Low.Sign() > 0)
			assert.True(t, k.High.Compare(k.Low) >= 0)
			if k.Closed {
				counts["kline/closed"]++
			}

		case *SubscriptionEvent:
			counts[e.Event]++
			assert.NotEmpty(t, e.Subscriptions)

		case *ErrorEvent:
			counts["error"]++
			assert.Equal(t, []string{"market nosuchmarket does not exist"}, e.Errors)
			assert.Equal(t, int64(1798544035747), e.Timestamp)

		default:
			t.Errorf("unexpected event type %T", e)
		}
	}

	assert.Equal(t, map[string]int{
		"book/snapshot": 3, "book/update": 664,
		"trade/snapshot": 3, "trade/update": 8,
		"kline/snapshot": 3, "kline/update": 11, "kline/closed": 3,
		"subscribed": 1, "unsubscribed": 1, "error": 1,
	}, counts)
}

func TestParseMessage_RecordedPrivateSpot(t *testing.T) {
	counts := map[string]int{}
	for _, msg := range loadMessages(t, "private_spot.jsonl") {
		e, err := ParseMessage(msg)
		require.NoError(t, err, "message: %s", msg)

		checkOrders := func(orders []OrderUpdate) {
			assert.NotEmpty(t, orders)
			for _, o := range orders {
				assert.NotZero(t, o.ID)
				assert.NotZero(t, o.CreatedAtMs)
				assert.NotZero(t, o.UpdateTime)
				assert.NotEmpty(t, o.State)
				assert.NotEmpty(t, o.Market)
				assert.NotEmpty(t, o.Side)
				assert.True(t, o.Volume.Sign() > 0)
			}
		}
		checkTrades := func(trades []TradeUpdate) {
			assert.NotEmpty(t, trades)
			for _, trade := range trades {
				assert.NotZero(t, trade.ID)
				assert.NotZero(t, trade.OrderID)
				assert.NotEmpty(t, trade.Market)
				assert.NotEmpty(t, trade.FeeCurrency)
				assert.True(t, trade.Price.Sign() > 0)
				assert.True(t, trade.Volume.Sign() > 0)
				assert.False(t, trade.Timestamp.Time().IsZero())
			}
		}

		switch e := e.(type) {
		case *AuthEvent:
			counts["auth"]++
		case *OrderSnapshotEvent:
			counts[e.Event]++
			assert.NotZero(t, e.Timestamp)
			checkOrders(e.Orders)
		case *OrderUpdateEvent:
			counts[e.Event]++
			assert.NotZero(t, e.Timestamp)
			checkOrders(e.Orders)
		case *TradeSnapshotEvent:
			counts[e.Event]++
			assert.NotZero(t, e.Timestamp)
			checkTrades(e.Trades)
		case *TradeUpdateEvent:
			counts[e.Event]++
			assert.NotZero(t, e.Timestamp)
			checkTrades(e.Trades)
		case *AccountUpdateEvent:
			counts[e.Event]++
			assert.NotZero(t, e.Timestamp)
			assert.NotEmpty(t, e.Balances)
			for _, b := range e.Balances {
				assert.NotEmpty(t, b.Currency)
				assert.Equal(t, "main", b.SubAccount)
			}
		default:
			t.Errorf("unexpected event type %T", e)
		}
	}

	assert.Equal(t, map[string]int{
		"auth":           1,
		"order_snapshot": 1, "order_update": 4,
		"trade_snapshot": 1, "trade_update": 1,
		"account_snapshot": 1, "account_update": 7,
	}, counts)
}

func TestParseMessage_Book(t *testing.T) {
	e := parseAs[*BookEvent](t, `{"c":"book","M":"ethusdt","e":"update","a":[],"b":[["1547.98","0"],["1544.89","0.01019"]],"T":1798543960843,"fi":171595,"li":171596,"v":1798526542255}`)
	assert.Equal(t, "book", e.Channel)
	assert.Equal(t, BookEventUpdate, e.Event)
	assert.Equal(t, "ethusdt", e.Market)
	assert.Equal(t, int64(1798543960843), e.Timestamp)
	assert.Equal(t, int64(1798543960843), e.Time().UnixMilli())
	assert.Equal(t, int64(171595), e.FirstUpdateID)
	assert.Equal(t, int64(171596), e.LastUpdateID)
	assert.Equal(t, int64(1798526542255), e.Version)
	assert.Empty(t, e.Asks)
	// a zero volume is a level removal and must be kept
	assert.Equal(t, PriceVolumeSliceFromText("1547.98, 0\n1544.89, 0.01019"), e.Bids)

	book, err := e.OrderBook()
	assert.NoError(t, err)
	assert.Equal(t, "ETHUSDT", book.Symbol)
	assert.Equal(t, int64(171596), book.LastUpdateId)
}

func TestParseMessage_BookMalformedEntries(t *testing.T) {
	for _, entries := range []string{`[["1547.98"]]`, `[[]]`, `[["abc","1"]]`, `[["1","abc"]]`, `["1547.98"]`} {
		t.Run(entries, func(t *testing.T) {
			for _, side := range []string{"a", "b"} {
				_, err := ParseMessage([]byte(`{"c":"book","M":"ethusdt","e":"update","` + side + `":` + entries + `,"T":1}`))
				assert.Error(t, err)
			}
		})
	}
}

// "t" (the trades) and "T" (the timestamp) differ by case only.
func TestParseMessage_PublicTrade(t *testing.T) {
	e := parseAs[*PublicTradeEvent](t, `{"c":"trade","M":"btcusdt","e":"update","t":[{"p":"48324.93","v":"0.002278","T":1798543972412,"tr":"DOWN","rpi":false}],"T":1798543972426}`)
	assert.Equal(t, &PublicTradeEvent{
		Event: "update", Market: "btcusdt", Channel: "trade", Timestamp: 1798543972426,
		Trades: []TradeEntry{{Trend: "down", Price: "48324.93", Volume: "0.002278", Timestamp: 1798543972412}},
	}, e)
	assert.Equal(t, int64(1798543972412), e.Trades[0].Time().UnixMilli())
}

func TestParseMessage_KLine(t *testing.T) {
	e := parseAs[*KLineEvent](t, `{"c":"kline","M":"btcusdt","e":"update","T":1798543973540,"k":{"ST":1798543920000,"ET":1798543979999,"M":"btcusdt","R":"1m","O":"48313.73","H":"48324.93","L":"48310.01","C":"48320.5","v":"0.009365","qv":"452.50099706000003","ti":158894663,"x":true}}`)
	assert.Equal(t, "kline", e.Channel)
	assert.Equal(t, "update", e.Event)
	assert.Equal(t, "btcusdt", e.Market)
	assert.Equal(t, int64(1798543973540), e.Timestamp)

	k := e.KLine.KLine()
	assert.Equal(t, "BTCUSDT", k.Symbol)
	assert.Equal(t, "1m", k.Interval.String())
	assert.Equal(t, int64(1798543920000), k.StartTime.UnixMilli())
	assert.Equal(t, int64(1798543979999), k.EndTime.UnixMilli())
	assert.Equal(t, Number("48313.73"), k.Open)
	assert.Equal(t, Number("48324.93"), k.High)
	assert.Equal(t, Number("48310.01"), k.Low)
	assert.Equal(t, Number("48320.5"), k.Close)
	assert.Equal(t, Number("0.009365"), k.Volume)
	assert.True(t, k.Closed)
}

// "e" (the event name) and "E" (the error list) differ by case only.
func TestParseMessage_Error(t *testing.T) {
	// both key orders, so that neither can overwrite the other
	for _, payload := range []string{
		`{"e":"error","E":["first","second"],"i":"cmd-1","T":1798544035747,"co":0}`,
		`{"E":["first","second"],"e":"error","T":1798544035747,"i":"cmd-1"}`,
	} {
		e := parseAs[*ErrorEvent](t, payload)
		assert.Equal(t, []string{"first", "second"}, e.Errors)
		assert.Equal(t, "cmd-1", e.CommandID)
		assert.Equal(t, int64(1798544035747), e.Time().UnixMilli())
	}
}

func TestParseMessage_Auth(t *testing.T) {
	e := parseAs[*AuthEvent](t, `{"e":"authenticated","i":"cmd-1","T":1798544048358}`)
	assert.Equal(t, &AuthEvent{Event: "authenticated", ID: "cmd-1", Timestamp: 1798544048358}, e)
}

func TestParseMessage_Subscription(t *testing.T) {
	for _, event := range []string{"subscribed", "unsubscribed"} {
		e := parseAs[*SubscriptionEvent](t, `{"e":"`+event+`","s":[{"channel":"book","market":"btcusdt","depth":5},{"channel":"trade","market":"btcusdt"}],"i":"cmd-1","T":1798544035747}`)
		assert.Equal(t, event, e.Event)
		assert.Equal(t, "cmd-1", e.CommandID)
		assert.Equal(t, int64(1798544035747), e.Time().UnixMilli())
		if assert.Len(t, e.Subscriptions, 2) {
			assert.Equal(t, "book", e.Subscriptions[0].Channel)
			assert.Equal(t, "btcusdt", e.Subscriptions[0].Market)
			assert.Equal(t, 5, e.Subscriptions[0].Depth)
			assert.Equal(t, "trade", e.Subscriptions[1].Channel)
		}
	}
}

func TestParseMessage_Order(t *testing.T) {
	const order = `{"i":2542783840,"sa":"main","sd":"bid","ot":"market","p":null,"sp":null,"ap":"48299.6","v":"0.000249","rv":"0.0","ev":"0.000249","S":"done","M":"btcusdt","tc":1,"T":1798544055000,"TU":1798544055754,"gi":7,"ci":"client-oid-1"}`

	check := func(t *testing.T, orders []OrderUpdate) {
		if assert.Len(t, orders, 1) {
			assert.Equal(t, OrderUpdate{
				ID: 2542783840, Side: "bid", OrderType: "market",
				AveragePrice: Number("48299.6"), Volume: Number("0.000249"), ExecutedVolume: Number("0.000249"),
				State: "done", Market: "btcusdt", TradesCount: 1, GroupID: 7, ClientOID: "client-oid-1",
				CreatedAtMs: 1798544055000, UpdateTime: 1798544055754,
				Price: Number(0), StopPrice: Number(0), RemainingVolume: Number(0),
			}, orders[0])
		}
	}

	for _, event := range []string{"order_update", "mwallet_order_update"} {
		e := parseAs[*OrderUpdateEvent](t, `{"c":"user","e":"`+event+`","o":[`+order+`],"T":1798544055882}`)
		assert.Equal(t, BaseEvent{Event: event, Timestamp: 1798544055882}, e.BaseEvent)
		check(t, e.Orders)
	}
	for _, event := range []string{"order_snapshot", "mwallet_order_snapshot"} {
		e := parseAs[*OrderSnapshotEvent](t, `{"c":"user","e":"`+event+`","o":[`+order+`],"T":1798544055882}`)
		assert.Equal(t, BaseEvent{Event: event, Timestamp: 1798544055882}, e.BaseEvent)
		check(t, e.Orders)
	}

	t.Run("a malformed order does not drop the others", func(t *testing.T) {
		e := parseAs[*OrderUpdateEvent](t, `{"c":"user","e":"order_update","o":[{"i":"not a number"},`+order+`],"T":1798544055882}`)
		check(t, e.Orders)
	})
}

// "m" (maker) and "M" (market), "t" (the trades) and "T" (the timestamp) differ by case only.
func TestParseMessage_Trade(t *testing.T) {
	const trade = `{"m":true,"i":68444,"p":"21499.0","v":"0.2658","fn":"5714.4342","M":"ethtwd","T":1521726960357,"TU":1521726960400,"sd":"bid","f":"3.2","fc":"twd","fd":true,"oi":7423}`

	check := func(t *testing.T, trades []TradeUpdate) {
		if assert.Len(t, trades, 1) {
			assert.Equal(t, uint64(68444), trades[0].ID)
			assert.Equal(t, "bid", trades[0].Side)
			assert.Equal(t, "ethtwd", trades[0].Market)
			assert.Equal(t, Number("21499.0"), trades[0].Price)
			assert.Equal(t, Number("0.2658"), trades[0].Volume)
			assert.Equal(t, Number("5714.4342"), trades[0].Funds)
			assert.Equal(t, "3.2", trades[0].Fee.String())
			assert.Equal(t, "twd", trades[0].FeeCurrency)
			assert.True(t, trades[0].FeeDiscounted)
			assert.True(t, trades[0].Maker)
			assert.Equal(t, uint64(7423), trades[0].OrderID)
			assert.Equal(t, int64(1521726960357), trades[0].Timestamp.Time().UnixMilli())
			assert.Equal(t, int64(1521726960400), trades[0].UpdateTime.Time().UnixMilli())
		}
	}

	for _, event := range []string{
		"trade_update", "fast_trade_update", "trade_fast_update",
		"mwallet_trade_update", "mwallet_trade_fast_update", "mwallet_fast_trade_update",
	} {
		e := parseAs[*TradeUpdateEvent](t, `{"c":"user","e":"`+event+`","t":[`+trade+`],"T":1591786735192}`)
		assert.Equal(t, BaseEvent{Event: event, Timestamp: 1591786735192}, e.BaseEvent)
		check(t, e.Trades)
	}
	for _, event := range []string{"trade_snapshot", "mwallet_trade_snapshot"} {
		e := parseAs[*TradeSnapshotEvent](t, `{"c":"user","e":"`+event+`","t":[`+trade+`],"T":1591786735192}`)
		assert.Equal(t, BaseEvent{Event: event, Timestamp: 1591786735192}, e.BaseEvent)
		check(t, e.Trades)
	}
}

func TestParseMessage_Account(t *testing.T) {
	for _, event := range []string{"account_snapshot", "account_update", "mwallet_account_snapshot", "mwallet_account_update"} {
		e := parseAs[*AccountUpdateEvent](t, `{"c":"user","e":"`+event+`","B":[{"sa":"main","cu":"usdt","av":"100.5","l":"2.25","stk":null,"TU":1798495225659}],"T":1798544051498}`)
		assert.Equal(t, BaseEvent{Event: event, Timestamp: 1798544051498}, e.BaseEvent)
		assert.Equal(t, []BalanceMessage{{Currency: "usdt", Available: Number("100.5"), Locked: Number("2.25"), SubAccount: "main"}}, e.Balances)
	}
}

// The margin messages are written by hand, there is no recording of them.
func TestParseMessage_Margin(t *testing.T) {
	for _, event := range []string{"ad_ratio_snapshot", "ad_ratio_update"} {
		e := parseAs[*ADRatioEvent](t, `{"c":"user","e":"`+event+`","ad":{"ad":"1.5","as":"300","db":"200","idxp":[{"M":"btcusdt","p":"48299.6"}],"TU":1798544051498},"T":1798544051500}`)
		assert.Equal(t, Number("1.5"), e.ADRatio.ADRatio)
		assert.Equal(t, Number(300), e.ADRatio.AssetInUSDT)
		assert.Equal(t, Number(200), e.ADRatio.DebtInUSDT)
		assert.Equal(t, int64(1798544051498), e.ADRatio.TU.Time().UnixMilli())
		if assert.Len(t, e.ADRatio.IndexPrices, 1) {
			assert.Equal(t, "btcusdt", e.ADRatio.IndexPrices[0].Market)
			assert.Equal(t, Number("48299.6"), e.ADRatio.IndexPrices[0].Price)
		}
	}
	for _, event := range []string{"borrowing_snapshot", "borrowing_update"} {
		e := parseAs[*DebtEvent](t, `{"c":"user","e":"`+event+`","db":[{"cu":"usdt","dbp":"1000","dbi":"0.5","TU":1798544051498}],"T":1798544051500}`)
		if assert.Len(t, e.Debts, 1) {
			assert.Equal(t, "usdt", e.Debts[0].Currency)
			assert.Equal(t, Number(1000), e.Debts[0].DebtPrincipal)
			assert.Equal(t, Number("0.5"), e.Debts[0].DebtInterest)
			assert.Equal(t, int64(1798544051498), e.Debts[0].TU.Time().UnixMilli())
		}
	}
}

func TestParseMessage_Unsupported(t *testing.T) {
	for _, payload := range []string{
		`{}`,
		`{"e":"unknown"}`,
		`{"c":"unknown","e":"update"}`,
		`{"c":"user","e":"unknown"}`,
		`{"c":"user","e":"error","E":["oops"]}`,
	} {
		_, err := ParseMessage([]byte(payload))
		assert.ErrorIs(t, err, ErrMessageTypeNotSupported, "payload: %s", payload)
	}
}

func TestParseMessage_InvalidJSON(t *testing.T) {
	for _, payload := range []string{``, `not json`, `{"c":"book"`} {
		_, err := ParseMessage([]byte(payload))
		assert.Error(t, err, "payload: %q", payload)
	}
}

func BenchmarkParseMessage(b *testing.B) {
	for _, name := range []string{"public.jsonl", "private_spot.jsonl"} {
		b.Run(name, func(b *testing.B) {
			messages := loadMessages(b, name)
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if _, err := ParseMessage(messages[i%len(messages)]); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
