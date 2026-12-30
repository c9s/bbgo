package okex

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/batch"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

const testSwapInstID = "BTC-USDT-SWAP"

type testBill struct {
	id   int64
	time time.Time
	pnl  string
}

func (b testBill) json() string {
	subType := "174"
	if strings.HasPrefix(b.pnl, "-") {
		subType = "173"
	}
	// balChg differs from pnl on purpose, pnl is the funding payment
	return fmt.Sprintf(
		`{"billId":"%d","type":"8","subType":"%s","instType":"SWAP","instId":"%s","ccy":"USDT",`+
			`"balChg":"0","posBalChg":"","pnl":"%s","fee":"","tradeId":"","notes":"note","ts":"%d"}`,
		b.id, subType, testSwapInstID, b.pnl, b.time.UnixMilli())
}

// newBillsTestExchange serves the given bills (the most recent first) with the OKX pagination and time filters.
func newBillsTestExchange(t *testing.T, bills []testBill) (*Exchange, *[]url.Values) {
	ex := New("key", "secret", "passphrase")
	ex.IsFutures = true

	var queries []url.Values
	transport := &httptesting.MockTransport{}
	ex.client.HttpClient.Transport = transport
	transport.GET("/api/v5/account/bills-archive", func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		queries = append(queries, q)

		num := func(key string) int64 {
			if q.Get(key) == "" {
				return 0
			}
			n, err := strconv.ParseInt(q.Get(key), 10, 64)
			require.NoError(t, err)
			return n
		}

		var rows []string
		for _, b := range bills {
			ms := b.time.UnixMilli()
			if (num("after") > 0 && b.id >= num("after")) ||
				(num("begin") > 0 && ms < num("begin")) || (num("end") > 0 && ms > num("end")) {
				continue
			}
			if int64(len(rows)) == num("limit") {
				break
			}
			rows = append(rows, b.json())
		}
		return httptesting.BuildResponseString(http.StatusOK,
			`{"code":"0","msg":"","data":[`+strings.Join(rows, ",")+`]}`), nil
	})
	return ex, &queries
}

// newHourlyBills builds n hourly bills ending at the given time, the most recent first
func newHourlyBills(n int, end time.Time) []testBill {
	bills := make([]testBill, n)
	for i := range bills {
		bills[i] = testBill{id: int64(1000 + n - i), time: end.Add(-time.Duration(i) * time.Hour), pnl: "0.5"}
	}
	return bills
}

func TestExchange_QueryFuturesIncomeHistory(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Truncate(time.Millisecond)

	t.Run("request and conversion", func(t *testing.T) {
		ex, queries := newBillsTestExchange(t, []testBill{
			{id: 623950854533513219, time: now.Add(-time.Hour), pnl: "-1.25"},
			{id: 623950854533513218, time: now.Add(-9 * time.Hour), pnl: "2.5"},
		})
		start, end := now.Add(-24*time.Hour), now
		incomes, err := ex.QueryFuturesIncomeHistory(ctx, "BTCUSDT", types.FuturesIncomeFundingFee, &start, &end)
		require.NoError(t, err)

		require.Len(t, *queries, 1)
		assert.Equal(t, url.Values{
			"instType": {"SWAP"},
			"instId":   {testSwapInstID},
			"type":     {"8"},
			"begin":    {strconv.FormatInt(start.UnixMilli(), 10)},
			"end":      {strconv.FormatInt(end.UnixMilli(), 10)},
			"limit":    {"100"},
		}, (*queries)[0])

		require.Len(t, incomes, 2)
		assert.Equal(t, types.ExchangeOKEx, incomes[0].Exchange)
		assert.Equal(t, "BTCUSDT", incomes[0].Symbol)
		assert.Equal(t, types.FuturesIncomeFundingFee, incomes[0].IncomeType)
		assert.Equal(t, "USDT", incomes[0].Asset)
		assert.Equal(t, "note", incomes[0].Info)
		assert.Equal(t, int64(623950854533513219), incomes[0].TxnID)
		assert.True(t, now.Add(-time.Hour).Equal(incomes[0].Time))
		assert.Equal(t, Number(-1.25).String(), incomes[0].Income.String())
		assert.Equal(t, Number(2.5).String(), incomes[1].Income.String())
	})

	t.Run("all symbols and no time range", func(t *testing.T) {
		ex, queries := newBillsTestExchange(t, newHourlyBills(1, now))
		incomes, err := ex.QueryFuturesIncomeHistory(ctx, "", types.FuturesIncomeFundingFee, nil, nil)
		require.NoError(t, err)
		assert.Len(t, incomes, 1)
		for _, key := range []string{"instId", "begin", "end", "after"} {
			assert.False(t, (*queries)[0].Has(key), key)
		}
	})

	t.Run("reads all pages", func(t *testing.T) {
		bills := newHourlyBills(130, now)
		ex, queries := newBillsTestExchange(t, bills)
		start, end := now.Add(-10*24*time.Hour), now
		incomes, err := ex.QueryFuturesIncomeHistory(ctx, "BTCUSDT", types.FuturesIncomeFundingFee, &start, &end)
		require.NoError(t, err)
		require.Len(t, incomes, 130)
		for i, income := range incomes {
			assert.Equal(t, bills[i].id, income.TxnID)
		}

		require.Len(t, *queries, 2)
		assert.False(t, (*queries)[0].Has("after"))
		assert.Equal(t, strconv.FormatInt(bills[99].id, 10), (*queries)[1].Get("after"))
	})

	t.Run("start time beyond the retention is clamped", func(t *testing.T) {
		ex, queries := newBillsTestExchange(t, nil)
		start, end := now.AddDate(-1, 0, 0), now
		original := start
		incomes, err := ex.QueryFuturesIncomeHistory(ctx, "BTCUSDT", types.FuturesIncomeFundingFee, &start, &end)
		require.NoError(t, err)
		assert.Empty(t, incomes)
		assert.Equal(t, original, start, "the caller's start time must not be modified")

		begin, err := strconv.ParseInt((*queries)[0].Get("begin"), 10, 64)
		require.NoError(t, err)
		assert.WithinDuration(t, now.Add(-maxHistoricalDataQueryPeriod), time.UnixMilli(begin), time.Minute)
	})

	t.Run("rejected without a request", func(t *testing.T) {
		ex, queries := newBillsTestExchange(t, nil)
		_, err := ex.QueryFuturesIncomeHistory(ctx, "BTCUSDT", types.FuturesIncomeCommission, nil, nil)
		assert.ErrorContains(t, err, "unsupported futures income type")

		ex.IsFutures = false
		_, err = ex.QueryFuturesIncomeHistory(ctx, "BTCUSDT", types.FuturesIncomeFundingFee, nil, nil)
		assert.ErrorContains(t, err, "non-futures")
		assert.Empty(t, *queries)
	})
}

// the server ignores the filters and the cursor here
func TestExchange_QueryFuturesIncomeHistory_UnfilteredResponse(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	serve := func(bills []testBill) *Exchange {
		ex := New("key", "secret", "passphrase")
		ex.IsFutures = true
		transport := &httptesting.MockTransport{}
		ex.client.HttpClient.Transport = transport
		rows := make([]string, len(bills))
		for i, b := range bills {
			rows[i] = b.json()
		}
		transport.GET("/api/v5/account/bills-archive", func(*http.Request) (*http.Response, error) {
			return httptesting.BuildResponseString(http.StatusOK, `{"code":"0","data":[`+strings.Join(rows, ",")+`]}`), nil
		})
		return ex
	}

	t.Run("out of range rows are dropped", func(t *testing.T) {
		bills := newHourlyBills(5, now)
		start, end := bills[3].time, bills[1].time
		incomes, err := serve(bills).QueryFuturesIncomeHistory(
			context.Background(), "BTCUSDT", types.FuturesIncomeFundingFee, &start, &end)
		require.NoError(t, err)
		require.Len(t, incomes, 3)
		assert.Equal(t, bills[1].id, incomes[0].TxnID)
		assert.Equal(t, bills[3].id, incomes[2].TxnID)
	})

	t.Run("stuck cursor is an error", func(t *testing.T) {
		_, err := serve(newHourlyBills(100, now)).QueryFuturesIncomeHistory(
			context.Background(), "BTCUSDT", types.FuturesIncomeFundingFee, nil, nil)
		assert.ErrorContains(t, err, "does not advance")
	})
}

func TestExchange_QueryFundingFeeHistory(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	ex, _ := newBillsTestExchange(t, []testBill{{id: 42, time: now, pnl: "-1.25"}})
	fees, err := ex.QueryFundingFeeHistory(context.Background(), "BTCUSDT", nil, nil)
	require.NoError(t, err)
	require.Len(t, fees, 1)
	assert.Equal(t, types.ExchangeOKEx, fees[0].Exchange)
	assert.Equal(t, "BTCUSDT", fees[0].Symbol)
	assert.Equal(t, "USDT", fees[0].Asset)
	assert.Equal(t, int64(42), fees[0].Txn)
	assert.True(t, now.Equal(fees[0].Time))
	assert.Equal(t, Number(-1.25).String(), fees[0].Amount.String())
}

func TestExchange_FuturesIncomeBatchQuery(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	ex, _ := newBillsTestExchange(t, newHourlyBills(130, now))

	q := batch.FuturesIncomeBatchQuery{FuturesIncomeHistoryService: ex}
	dataC, errC := q.Query(context.Background(), "BTCUSDT", types.FuturesIncomeFundingFee, now.Add(-10*24*time.Hour), now)

	seen := map[int64]int{}
	for income := range dataC {
		seen[income.TxnID]++
	}
	require.NoError(t, <-errC)
	assert.Len(t, seen, 130)
	for id, n := range seen {
		assert.Equal(t, 1, n, "bill %d", id)
	}
}
