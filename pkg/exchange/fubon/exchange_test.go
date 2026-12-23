package fubon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/batch"
	"github.com/c9s/bbgo/pkg/exchange/fubon/fubonapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type fakeBar struct {
	bar         fubonapi.Candle
	tradingDate string
	session     fubonapi.Session
}

type fakeAPI struct {
	products   []fubonapi.Product
	bars       []fakeBar
	quotes     map[string]*fubonapi.Quote
	requests   []url.Values
	paths      []string
	rejectOnce bool
	refreshes  int
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func response(status int, v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(b)))}
}

func newFake(t *testing.T) (*Exchange, *fakeAPI) {
	t.Helper()
	f := &fakeAPI{products: []fubonapi.Product{
		{Symbol: "TXF", ContractSize: fixedpoint.NewFromInt(200)},
		{Symbol: "MXF", ContractSize: fixedpoint.NewFromInt(50)},
		{Symbol: "TMF", ContractSize: fixedpoint.NewFromInt(10)},
	}, quotes: make(map[string]*fubonapi.Quote)}
	e := New("")
	e.now = func() time.Time { return at("2026-06-01T00:00:00+08:00") }
	e.client = fubonapi.NewClient(func(ctx context.Context, refresh bool) (string, error) {
		if refresh {
			f.refreshes++
			return "new", nil
		}
		return "old", nil
	})
	e.client.HttpClient.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		f.paths = append(f.paths, req.URL.Path)
		if f.rejectOnce && strings.Contains(req.URL.Path, "historical/candles") && req.Header.Get("X-SDK-TOKEN") == "old" {
			f.rejectOnce = false
			return response(401, map[string]string{"message": "expired"}), nil
		}
		q := req.URL.Query()
		f.requests = append(f.requests, q)
		switch {
		case strings.HasSuffix(req.URL.Path, "/intraday/products"):
			return response(200, fubonapi.ProductsResponse{Data: f.products}), nil
		case strings.Contains(req.URL.Path, "/historical/candles/"):
			var bars []fubonapi.Candle
			for _, b := range f.bars {
				if string(b.session) == q.Get("session") && b.tradingDate >= q.Get("from") && b.tradingDate <= q.Get("to") {
					bars = append(bars, b.bar)
				}
			}
			if len(bars) == 0 {
				return response(404, map[string]string{"message": "not found"}), nil
			}
			return response(200, fubonapi.HistoricalCandlesResponse{Data: bars}), nil
		case strings.Contains(req.URL.Path, "/intraday/quote/"):
			quote := f.quotes[q.Get("session")]
			if quote == nil {
				return response(404, map[string]string{"message": "not found"}), nil
			}
			body := map[string]any{
				"openPrice": quote.OpenPrice, "highPrice": quote.HighPrice, "lowPrice": quote.LowPrice,
				"total": quote.Total,
			}
			if quote.LastTrade != nil {
				body["lastTrade"] = map[string]any{
					"time": quote.LastTrade.Time.Time().UnixMicro(), "price": quote.LastTrade.Price,
					"bid": quote.LastTrade.Bid, "ask": quote.LastTrade.Ask,
				}
			}
			return response(200, body), nil
		}
		t.Fatalf("unexpected request: %s", req.URL)
		return nil, nil
	})
	return e, f
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func bar(s, tradingDate string, session fubonapi.Session) fakeBar {
	one := fixedpoint.NewFromInt(1)
	return fakeBar{bar: fubonapi.Candle{Date: at(s), Open: one, High: one, Low: one, Close: one, Volume: one}, tradingDate: tradingDate, session: session}
}

// query passes the times in another time zone, because the trading dates must not depend on it.
func query(t *testing.T, e *Exchange, from, to string, limit int) []types.KLine {
	t.Helper()
	other := time.FixedZone("other", -5*3600)
	s, end := at(from).In(other), at(to).In(other)
	got, err := e.QueryKLines(context.Background(), "MXFTWD", types.Interval1m, types.KLineQueryOptions{StartTime: &s, EndTime: &end, Limit: limit})
	require.NoError(t, err)
	return got
}

func TestMarkets(t *testing.T) {
	e, f := newFake(t)
	markets, err := e.QueryMarkets(context.Background())
	require.NoError(t, err)
	require.Len(t, markets, 3)
	for root, size := range map[string]int64{"TXF": 200, "MXF": 50, "TMF": 10} {
		m := markets[root+"TWD"]
		require.Equal(t, root, m.LocalSymbol)
		require.Equal(t, fixedpoint.NewFromInt(size), m.ContractValue)
		require.Equal(t, m.ContractValue, m.MinQuantity)
		require.Equal(t, fixedpoint.NewFromInt(1), m.StepSize)
		require.Equal(t, fixedpoint.NewFromInt(1), m.TickSize)
		require.Equal(t, "TWD", m.QuoteCurrency)
	}
	require.Equal(t, "FUTURE", f.requests[0].Get("type"))
	f.products = f.products[:2]
	_, err = e.QueryMarkets(context.Background())
	require.ErrorContains(t, err, "TMF")
	f.products = append(f.products, fubonapi.Product{Symbol: "TMF"})
	_, err = e.QueryMarkets(context.Background())
	require.ErrorContains(t, err, "TMF")
}

func TestKLinesTradingDatesAndWindows(t *testing.T) {
	e, f := newFake(t)
	f.bars = []fakeBar{
		bar("2026-01-01T08:45:00+08:00", "2026-01-01", fubonapi.SessionRegular),
		bar("2026-01-30T15:00:00+08:00", "2026-02-02", fubonapi.SessionAfterHours),
		bar("2026-01-31T08:45:00+08:00", "2026-01-31", fubonapi.SessionRegular),
		bar("2026-02-13T15:00:00+08:00", "2026-02-25", fubonapi.SessionAfterHours),
		bar("2026-03-12T08:45:00+08:00", "2026-03-12", fubonapi.SessionRegular),
	}
	got := query(t, e, "2026-01-01T00:00:00+08:00", "2026-03-13T00:00:00+08:00", 0)
	require.Len(t, got, 2)
	require.Equal(t, fixedpoint.NewFromInt(50), got[0].Volume)
	require.True(t, got[0].QuoteVolume.IsZero())
	require.Equal(t, at("2026-01-30T15:00:00+08:00"), got[1].StartTime.Time())
	require.Equal(t, got[0].StartTime.Time().Add(time.Minute-time.Millisecond), got[0].EndTime.Time())
	// A no-limit query returns one complete non-empty window. The next query begins at its end.
	s := at("2026-01-31T00:00:00+08:00")
	got, err := e.QueryKLines(context.Background(), "MXFTWD", types.Interval1m, types.KLineQueryOptions{StartTime: &s, EndTime: ptr(at("2026-03-13T00:00:00+08:00")), Limit: 4})
	require.NoError(t, err)
	require.Len(t, got, 3)
	require.Equal(t, at("2026-02-13T15:00:00+08:00"), got[1].StartTime.Time())
	require.Equal(t, at("2026-03-12T08:45:00+08:00"), got[2].StartTime.Time())
	foundNightRange := false
	for _, req := range f.requests {
		if req.Get("session") == "AFTERHOURS" && req.Get("to") >= "2026-02-25" {
			foundNightRange = true
		}
	}
	require.True(t, foundNightRange)
}

func ptr(t time.Time) *time.Time { return &t }

func TestKLinesEmptyWindowAndBatch(t *testing.T) {
	e, f := newFake(t)
	f.bars = []fakeBar{
		bar("2026-01-01T08:45:00+08:00", "2026-01-01", fubonapi.SessionRegular),
		bar("2026-02-01T08:45:00+08:00", "2026-02-01", fubonapi.SessionRegular),
		bar("2026-03-12T08:45:00+08:00", "2026-03-12", fubonapi.SessionRegular),
	}
	got := query(t, e, "2026-01-02T00:00:00+08:00", "2026-03-13T00:00:00+08:00", 0)
	require.Len(t, got, 1)
	require.Equal(t, at("2026-02-01T08:45:00+08:00"), got[0].StartTime.Time())
	b := batch.KLineBatchQuery{Exchange: e, MaxRetries: 1}
	ch, errCh := b.Query(context.Background(), "MXFTWD", types.Interval1m, at("2026-01-01T00:00:00+08:00"), at("2026-03-13T00:00:00+08:00"))
	var times []time.Time
	for k := range ch {
		times = append(times, k.StartTime.Time())
	}
	for err := range errCh {
		require.NoError(t, err)
	}
	require.Len(t, times, 3)
	require.True(t, sort.SliceIsSorted(times, func(i, j int) bool { return times[i].Before(times[j]) }))
	require.Len(t, query(t, e, "2026-04-01T00:00:00+08:00", "2026-04-02T00:00:00+08:00", 0), 0)
}

func TestKLineLimitsAndGuards(t *testing.T) {
	e, f := newFake(t)
	f.bars = []fakeBar{
		bar("2026-05-29T08:45:00+08:00", "2026-05-29", fubonapi.SessionRegular),
		bar("2026-05-29T08:46:00+08:00", "2026-05-29", fubonapi.SessionRegular),
		bar("2026-05-29T08:47:00+08:00", "2026-05-29", fubonapi.SessionRegular),
	}
	s := at("2026-05-29T00:00:00+08:00")
	got, err := e.QueryKLines(context.Background(), "MXFTWD", types.Interval1m, types.KLineQueryOptions{StartTime: &s, Limit: 2})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, f.bars[0].bar.Date, got[0].StartTime.Time())
	got, err = e.QueryKLines(context.Background(), "MXFTWD", types.Interval1m, types.KLineQueryOptions{Limit: 2})
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, f.bars[2].bar.Date, got[1].StartTime.Time())
	// a large limit reaches back as far as it needs to, here 355 days
	f.bars = append(f.bars, bar("2025-06-16T08:45:00+08:00", "2025-06-16", fubonapi.SessionRegular))
	got, err = e.QueryKLines(context.Background(), "MXFTWD", types.Interval1h, types.KLineQueryOptions{Limit: 4600})
	require.NoError(t, err)
	require.Len(t, got, 4)
	n := len(f.paths)
	_, err = e.QueryKLines(context.Background(), "MXFTWD", types.Interval1d, types.KLineQueryOptions{})
	require.Error(t, err)
	_, err = e.QueryKLines(context.Background(), "BAD", types.Interval1m, types.KLineQueryOptions{})
	require.Error(t, err)
	require.Len(t, f.paths, n)
	a := e.SupportedInterval()
	delete(a, types.Interval1m)
	require.True(t, e.IsSupportedInterval(types.Interval1m))
}

func TestThirtyDayBoundary(t *testing.T) {
	e, f := newFake(t)
	f.bars = []fakeBar{
		bar("2026-01-30T23:59:00+08:00", "2026-02-02", fubonapi.SessionAfterHours),
		bar("2026-01-31T00:00:00+08:00", "2026-02-02", fubonapi.SessionAfterHours),
	}
	// limit 3, so that a kline returned by both windows is not cut off
	got := query(t, e, "2026-01-01T00:00:00+08:00", "2026-02-02T00:00:00+08:00", 3)
	require.Len(t, got, 2)
	require.Equal(t, f.bars[0].bar.Date, got[0].StartTime.Time())
	require.Equal(t, f.bars[1].bar.Date, got[1].StartTime.Time())
}

// 09:00 in Taipei is still the previous date in the zone that query uses.
func TestTradingDateIsTaipeiDate(t *testing.T) {
	e, f := newFake(t)
	f.bars = []fakeBar{bar("2026-05-28T08:45:00+08:00", "2026-05-28", fubonapi.SessionRegular)}
	require.Len(t, query(t, e, "2026-05-28T08:00:00+08:00", "2026-05-28T09:00:00+08:00", 0), 1)
	last := f.requests[len(f.requests)-1]
	require.Equal(t, "2026-05-28", last.Get("from"))
	require.Equal(t, "2026-05-28", last.Get("to"))
}

func TestSessionSkipAndClosed(t *testing.T) {
	e, f := newFake(t)
	e.now = func() time.Time { return at("2026-05-29T13:45:30+08:00") }
	f.bars = []fakeBar{bar("2026-05-29T13:45:00+08:00", "2026-05-29", fubonapi.SessionRegular), bar("2026-05-29T05:00:00+08:00", "2026-05-29", fubonapi.SessionAfterHours)}
	got := query(t, e, "2026-05-29T13:44:01+08:00", "2026-05-29T14:59:59+08:00", 0)
	require.Len(t, got, 1)
	require.False(t, got[0].Closed)
	require.Equal(t, "REGULAR", f.requests[len(f.requests)-1].Get("session"))
	n := len(f.requests)
	got = query(t, e, "2026-05-29T04:59:01+08:00", "2026-05-29T08:44:59+08:00", 0)
	require.Len(t, got, 1)
	require.Equal(t, "AFTERHOURS", f.requests[n].Get("session"))
	n = len(f.requests)
	got = query(t, e, "2026-05-29T05:01:00+08:00", "2026-05-29T08:44:00+08:00", 0)
	require.Empty(t, got)
	require.Len(t, f.requests, n)
}

func TestTokenRefreshDuringQuery(t *testing.T) {
	e, f := newFake(t)
	f.rejectOnce = true
	f.bars = []fakeBar{bar("2026-01-01T08:45:00+08:00", "2026-01-01", fubonapi.SessionRegular), bar("2026-02-01T08:45:00+08:00", "2026-02-01", fubonapi.SessionRegular)}
	got := query(t, e, "2026-01-01T00:00:00+08:00", "2026-02-02T00:00:00+08:00", 2)
	require.Len(t, got, 2)
	require.Equal(t, 1, f.refreshes)
}

func TestTickerAndReadOnly(t *testing.T) {
	e, f := newFake(t)
	quote := func(s string) *fubonapi.Quote {
		return &fubonapi.Quote{OpenPrice: fixedpoint.NewFromInt(1), HighPrice: fixedpoint.NewFromInt(2), LowPrice: fixedpoint.NewFromInt(1), Total: fubonapi.QuoteTotal{TradeVolume: fixedpoint.NewFromInt(3)}, LastTrade: &fubonapi.LastTrade{Price: fixedpoint.NewFromInt(2), Bid: fixedpoint.NewFromInt(1), Ask: fixedpoint.NewFromInt(3), Time: fubonapi.MicrosecondTime(at(s))}}
	}
	f.quotes[""] = quote("2026-05-29T13:00:00+08:00")
	f.quotes["afterhours"] = quote("2026-05-29T15:00:00+08:00")
	ticker, err := e.QueryTicker(context.Background(), "MXFTWD")
	require.NoError(t, err)
	require.True(t, at("2026-05-29T15:00:00+08:00").Equal(ticker.Time))
	require.Equal(t, fixedpoint.NewFromInt(150), ticker.Volume)
	f.quotes[""] = &fubonapi.Quote{}
	_, err = e.QueryTicker(context.Background(), "MXFTWD")
	require.NoError(t, err)
	f.quotes[""] = quote("2026-05-29T13:00:00+08:00")
	delete(f.quotes, "afterhours")
	_, err = e.QueryTicker(context.Background(), "MXFTWD")
	require.NoError(t, err)
	tickers, err := e.QueryTickers(context.Background())
	require.NoError(t, err)
	require.Len(t, tickers, 3)
	tickers, err = e.QueryTickers(context.Background(), "MXFTWD")
	require.NoError(t, err)
	require.Len(t, tickers, 1)
	f.quotes[""] = &fubonapi.Quote{}
	_, err = e.QueryTicker(context.Background(), "MXFTWD")
	require.ErrorContains(t, err, "no last trade")
	ctx := context.Background()
	_, err = e.QueryAccount(ctx)
	require.ErrorIs(t, err, errReadOnly)
	_, err = e.QueryAccountBalances(ctx)
	require.ErrorIs(t, err, errReadOnly)
	_, err = e.SubmitOrder(ctx, types.SubmitOrder{})
	require.ErrorIs(t, err, errReadOnly)
	_, err = e.QueryOpenOrders(ctx, "MXFTWD")
	require.ErrorIs(t, err, errReadOnly)
	require.ErrorIs(t, e.CancelOrders(ctx), errReadOnly)
	_, err = e.CancelReplace(ctx, "", types.Order{})
	require.ErrorIs(t, err, errReadOnly)
	require.ErrorIs(t, e.NewStream().Connect(ctx), errReadOnly)
	require.True(t, errors.Is(unsupported("x"), errReadOnly))
}
