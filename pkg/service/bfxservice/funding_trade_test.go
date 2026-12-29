package bfxservice

import (
	"context"
	"testing"
	"time"

	"github.com/c9s/rockhopper/v2"
	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	sqlite3Migrations "github.com/c9s/bbgo/pkg/migrations/sqlite3"
	"github.com/c9s/bbgo/pkg/types"
)

func newTestService(ctx context.Context, t *testing.T) *FundingTradeService {
	dialect, err := rockhopper.LoadDialect("sqlite3")
	require.NoError(t, err)

	db, err := rockhopper.Open("sqlite3", dialect, ":memory:", rockhopper.TableName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// each connection of :memory: is a separate database
	db.SetMaxOpenConns(1)
	require.NoError(t, db.Touch(ctx))

	// the compiled migrations are the ones bbgo applies
	migrations := sqlite3Migrations.Migrations().FilterPackage([]string{rockhopper.DefaultPackageName})
	require.NoError(t, rockhopper.Upgrade(ctx, db, migrations))

	return &FundingTradeService{DB: sqlx.NewDb(db.DB, "sqlite3")}
}

func storedIDs(ctx context.Context, t *testing.T, s *FundingTradeService) []int64 {
	trades, err := s.Query(ctx, "fUST", time.Time{}, time.Time{})
	require.NoError(t, err)
	return idsOf(trades)
}

// assertTrades compares by value: the scanned times could have another location, and the
// decimals of the dnum build another representation.
func assertTrades(t *testing.T, expected, actual []FundingTrade) {
	require.Len(t, actual, len(expected))
	for i, e := range expected {
		a := actual[i]
		assert.Equal(t, e.ID, a.ID)
		assert.True(t, e.Time.Time().Equal(a.Time.Time()), "time of %d: %s != %s", e.ID, e.Time, a.Time)
		assert.Equal(t, e.Amount.String(), a.Amount.String())
		assert.Equal(t, e.Rate.String(), a.Rate.String())
		assert.Equal(t, e.Period, a.Period)
	}
}

func TestFundingTradeService_InsertAndQuery(t *testing.T) {
	ctx := context.Background()
	s := newTestService(ctx, t)

	_, _, ok, err := s.StoredRange(ctx, "fUST")
	require.NoError(t, err)
	assert.False(t, ok)

	n, err := s.Insert(ctx, "fUST", testTrades[:3])
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	// the stored ones are ignored, and the symbols are independent
	n, err = s.Insert(ctx, "fUST", testTrades[1:])
	require.NoError(t, err)
	assert.Equal(t, 4, n)

	n, err = s.Insert(ctx, "fBTC", testTrades[:1])
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	first, last, ok, err := s.StoredRange(ctx, "fUST")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, first.Equal(t0))
	assert.True(t, last.Equal(t0.Add(4*time.Second)))

	all, err := s.Query(ctx, "fUST", t0, time.Time{})
	require.NoError(t, err)
	assertTrades(t, testTrades, all)

	// until is exclusive
	some, err := s.Query(ctx, "fUST", t0.Add(time.Second), t0.Add(3*time.Second))
	require.NoError(t, err)
	assert.Equal(t, []int64{2, 3, 4, 5}, idsOf(some))

	// more than one batch
	var many []FundingTrade
	for i := range insertBatchSize*2 + 1 {
		many = append(many, FundingTrade{ID: int64(100 + i), Time: types.Time(t0.Add(time.Duration(i) * time.Millisecond)), Amount: number(1), Rate: number(0.0001), Period: 2})
	}

	n, err = s.Insert(ctx, "fETH", many)
	require.NoError(t, err)
	assert.Equal(t, len(many), n)

	stored, err := s.Query(ctx, "fETH", t0, time.Time{})
	require.NoError(t, err)
	assertTrades(t, many, stored)

	// the decimals are read back exactly, not truncated
	large := []FundingTrade{
		{ID: 1, Time: types.Time(t0), Amount: fixedpoint.MustNewFromString("-63662262.62662728"), Rate: fixedpoint.MustNewFromString("0.00749918"), Period: 120},
		{ID: 2, Time: types.Time(t0), Amount: fixedpoint.One, Rate: fixedpoint.MustNewFromString("0.00000003"), Period: 2},
	}
	_, err = s.Insert(ctx, "fUSD", large)
	require.NoError(t, err)

	stored, err = s.Query(ctx, "fUSD", t0, time.Time{})
	require.NoError(t, err)
	assertTrades(t, large, stored)
}

func TestFundingTradeService_Sync(t *testing.T) {
	ctx := context.Background()

	t.Run("resume and backfill", func(t *testing.T) {
		s := newTestService(ctx, t)

		m := &mockExchange{trades: testTrades[:5]}
		n, err := s.sync(ctx, m.syncer(t), t0.Add(2*time.Second))
		require.NoError(t, err)
		assert.Equal(t, 3, n)

		// new trades, and an earlier since
		m = &mockExchange{trades: testTrades}
		n, err = s.sync(ctx, m.syncer(t), t0)
		require.NoError(t, err)
		assert.Equal(t, 4, n)
		assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, storedIDs(ctx, t, s))

		// nothing new
		m = &mockExchange{trades: testTrades}
		n, err = s.sync(ctx, m.syncer(t), t0.Add(4*time.Second))
		require.NoError(t, err)
		assert.Equal(t, 0, n)
		assert.Equal(t, 1, m.requests)
	})

	t.Run("no gap when since is after the last stored trade", func(t *testing.T) {
		s := newTestService(ctx, t)
		_, err := s.Insert(ctx, "fUST", testTrades[:1])
		require.NoError(t, err)

		m := &mockExchange{trades: testTrades}
		_, err = s.sync(ctx, m.syncer(t), t0.Add(4*time.Second))
		require.NoError(t, err)
		assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, storedIDs(ctx, t, s))
	})

	t.Run("no gap after an interrupted backfill", func(t *testing.T) {
		s := newTestService(ctx, t)
		_, err := s.Insert(ctx, "fUST", testTrades[6:])
		require.NoError(t, err)

		// 1: forward, 2: the first backfill page, 3: failed
		m := &mockExchange{trades: testTrades, failAt: 3}
		_, err = s.sync(ctx, m.syncer(t), t0)
		require.Error(t, err)
		assert.Equal(t, []int64{5, 6, 7}, storedIDs(ctx, t, s))

		m = &mockExchange{trades: testTrades}
		_, err = s.sync(ctx, m.syncer(t), t0)
		require.NoError(t, err)
		assert.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, storedIDs(ctx, t, s))
	})

	t.Run("trading pairs are rejected", func(t *testing.T) {
		_, err := newTestService(ctx, t).Sync(ctx, bfxapi.NewClient(), "tBTCUSD", t0)
		assert.ErrorContains(t, err, "not a bitfinex funding symbol")
	})
}
