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
	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

var t0 = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

// testTrades has the trades 3, 4, 5 at the same millisecond across the boundary of the 3-trade pages
var testTrades = []FundingTrade{
	{ID: 1, Time: t0, Amount: 100, Rate: 0.0001, Period: 2},
	{ID: 2, Time: t0.Add(time.Second), Amount: -100, Rate: 0.0001, Period: 2},
	{ID: 3, Time: t0.Add(2 * time.Second), Amount: 100, Rate: 0.0001, Period: 2},
	{ID: 4, Time: t0.Add(2 * time.Second), Amount: 100, Rate: 0.0001, Period: 2},
	{ID: 5, Time: t0.Add(2 * time.Second), Amount: 100, Rate: 0.0001, Period: 2},
	{ID: 6, Time: t0.Add(3 * time.Second), Amount: 100, Rate: 0.0002, Period: 30},
	{ID: 7, Time: t0.Add(4 * time.Second), Amount: 100, Rate: 0.0003, Period: 120},
}

// mockExchange serves the public funding trades like Bitfinex does: start and end are inclusive,
// at most `limit` rows per page, sorted by time in the requested direction.
type mockExchange struct {
	trades   []FundingTrade
	requests int

	// failAt is the request number to fail at, zero means never
	failAt int
}

func (m *mockExchange) syncer(t *testing.T) *FundingTradeSyncer {
	transport := &httptesting.MockTransport{}
	transport.GET("/v2/trades/fUST/hist", func(req *http.Request) (*http.Response, error) {
		m.requests++
		if m.requests == m.failAt {
			return nil, errors.New("connection reset")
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
			if tr.Time.UnixMilli() < start || len(rows) == limit {
				continue
			}

			if end := query.Get("end"); end != "" {
				endMs, err := strconv.ParseInt(end, 10, 64)
				require.NoError(t, err)
				if tr.Time.UnixMilli() > endMs {
					continue
				}
			}

			rows = append(rows, []any{tr.ID, tr.Time.UnixMilli(), tr.Amount, tr.Rate, tr.Period})
		}

		return httptesting.BuildResponseJson(http.StatusOK, rows), nil
	})

	client := bfxapi.NewClient()
	client.HttpClient = &http.Client{Transport: transport}

	syncer := NewFundingTradeSyncer(client, "fUST", logrus.New())
	syncer.limiter = rate.NewLimiter(rate.Inf, 1)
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
		assert.Equal(t, -100.0, got[1].Amount, "the sign is kept")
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
}
