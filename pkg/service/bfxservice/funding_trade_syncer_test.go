package bfxservice

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

// number rounds to 8 decimals, unlike fixedpoint.NewFromFloat which truncates
func number(f float64) fixedpoint.Value {
	v, err := roundToFixedpoint(f)
	if err != nil {
		panic(err)
	}

	return v
}

var t0 = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

// testTrades has the trades 3, 4, 5 at the same millisecond across the boundary of the 3-trade pages
var testTrades = []FundingTrade{
	{ID: 1, Time: types.Time(t0), Amount: number(100), Rate: number(0.0001), Period: 2},
	{ID: 2, Time: types.Time(t0.Add(time.Second)), Amount: number(-100), Rate: number(0.0001), Period: 2},
	{ID: 3, Time: types.Time(t0.Add(2 * time.Second)), Amount: number(100), Rate: number(0.0001), Period: 2},
	{ID: 4, Time: types.Time(t0.Add(2 * time.Second)), Amount: number(100), Rate: number(0.0001), Period: 2},
	{ID: 5, Time: types.Time(t0.Add(2 * time.Second)), Amount: number(100), Rate: number(0.0001), Period: 2},
	{ID: 6, Time: types.Time(t0.Add(3 * time.Second)), Amount: number(100), Rate: number(0.0002), Period: 30},
	{ID: 7, Time: types.Time(t0.Add(4 * time.Second)), Amount: number(100), Rate: number(0.0003), Period: 120},
}

// mockExchange serves the public funding trades like Bitfinex does: start and end are inclusive,
// at most `limit` rows per page, sorted by time in the requested direction.
type mockExchange struct {
	trades   []FundingTrade
	requests int

	// failAt is the request number to fail at, zero means never
	failAt int

	// rateLimited is the number of the "too many requests" responses before the first page
	rateLimited int

	// retryAfter is the Retry-After header of these responses
	retryAfter string
}

func (m *mockExchange) syncer(t *testing.T) *FundingTradeSyncer {
	transport := &httptesting.MockTransport{}
	transport.GET("/v2/trades/fUST/hist", func(req *http.Request) (*http.Response, error) {
		m.requests++
		if m.requests == m.failAt {
			return nil, errors.New("connection reset")
		}

		if m.requests <= m.rateLimited {
			resp := httptesting.BuildResponseJson(http.StatusTooManyRequests, []any{"error", 11010, "ratelimit: error"})
			return httptesting.SetHeader(resp, "Retry-After", m.retryAfter), nil
		}

		query := req.URL.Query()
		start, err := strconv.ParseInt(query.Get("start"), 10, 64)
		require.NoError(t, err)

		limit, err := strconv.Atoi(query.Get("limit"))
		require.NoError(t, err)

		trades := slices.Clone(m.trades)
		if query.Get("sort") == "-1" {
			slices.Reverse(trades)
		}

		rows := [][]any{}
		for _, tr := range trades {
			if tr.Time.Time().UnixMilli() < start || len(rows) == limit {
				continue
			}

			if end := query.Get("end"); end != "" {
				endMs, err := strconv.ParseInt(end, 10, 64)
				require.NoError(t, err)
				if tr.Time.Time().UnixMilli() > endMs {
					continue
				}
			}

			rows = append(rows, []any{tr.ID, tr.Time.Time().UnixMilli(), tr.Amount.Float64(), tr.Rate.Float64(), tr.Period})
		}

		return httptesting.BuildResponseJson(http.StatusOK, rows), nil
	})

	limiter := bfxapi.GetPublicTradeHistoryBySymbolRequestLimiter
	limit := limiter.Limit()
	limiter.SetLimit(rate.Inf)
	t.Cleanup(func() { limiter.SetLimit(limit) })

	client := bfxapi.NewClient()
	client.HttpClient = &http.Client{Transport: transport}

	syncer := NewFundingTradeSyncer(client, "fUST", logrus.New())
	syncer.pageLimit = 3
	return syncer
}

func idsOf(trades []FundingTrade) (ids []int64) {
	for _, tr := range trades {
		ids = append(ids, tr.ID)
	}

	return ids
}

func TestFundingTradeSyncer(t *testing.T) {
	ctx := context.Background()

	var got []FundingTrade
	collect := func(page []FundingTrade) error {
		got = append(got, page...)
		return nil
	}

	t.Run("forward without duplicates", func(t *testing.T) {
		got = nil
		m := &mockExchange{trades: testTrades}
		require.NoError(t, m.syncer(t).Forward(ctx, t0, collect))
		assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, idsOf(got))
		assert.Equal(t, number(-100), got[1].Amount, "the sign is kept")
	})

	t.Run("forward from since", func(t *testing.T) {
		got = nil
		m := &mockExchange{trades: testTrades}
		require.NoError(t, m.syncer(t).Forward(ctx, t0.Add(3*time.Second), collect))
		assert.Equal(t, []int64{6, 7}, idsOf(got))
		assert.Equal(t, 1, m.requests)
	})

	t.Run("backward without duplicates", func(t *testing.T) {
		got = nil
		m := &mockExchange{trades: testTrades}
		require.NoError(t, m.syncer(t).Backward(ctx, t0.Add(time.Second), t0.Add(3*time.Second), collect))
		assert.Equal(t, []int64{6, 5, 4, 3, 2}, idsOf(got))
	})

	t.Run("error from the callback stops the sync", func(t *testing.T) {
		m := &mockExchange{trades: testTrades}
		errStore := errors.New("store")
		err := m.syncer(t).Forward(ctx, t0, func([]FundingTrade) error { return errStore })
		assert.ErrorIs(t, err, errStore)
		assert.Equal(t, 1, m.requests)
	})

	t.Run("rate limited request is retried", func(t *testing.T) {
		got = nil
		m := &mockExchange{trades: testTrades, rateLimited: 2, retryAfter: "0"}
		require.NoError(t, m.syncer(t).Forward(ctx, t0, collect))
		assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, idsOf(got))
	})

	t.Run("gives up when it stays rate limited", func(t *testing.T) {
		m := &mockExchange{trades: testTrades, rateLimited: 100, retryAfter: "0"}
		assert.ErrorContains(t, m.syncer(t).Forward(ctx, t0, collect), "429")
		assert.Equal(t, maxRateLimitRetries+1, m.requests)
	})

	t.Run("waits for the Retry-After time until canceled", func(t *testing.T) {
		m := &mockExchange{trades: testTrades, rateLimited: 100, retryAfter: "192"}
		ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		assert.ErrorIs(t, m.syncer(t).Forward(ctx, t0, collect), context.DeadlineExceeded)
		assert.Equal(t, 1, m.requests)
	})
}

func TestRetryAfter(t *testing.T) {
	assert.Equal(t, 192*time.Second, retryAfter(http.Header{"Retry-After": {"192"}}))
	assert.Equal(t, defaultRetryAfter, retryAfter(http.Header{}))
	assert.Equal(t, defaultRetryAfter, retryAfter(http.Header{"Retry-After": {"soon"}}))
}
