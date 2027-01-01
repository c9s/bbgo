package bfxfunding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/exchange/bitfinex"
	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

const testSymbol = "fUST"

// mockAccount is a Bitfinex account with a funding wallet of 1000 UST and its active funding offers
type mockAccount struct {
	mu     sync.Mutex
	nextID int64
	offers map[int64]float64

	// lent is the amount of the offers filled so far
	lent float64

	// loans and credits are the entries of the funding lent, history is the public funding trades
	loans, credits, history [][]any

	// offered is the total amount of the offers accepted at each rate
	offered map[string]float64

	// submitted is the number of the offers accepted by the exchange
	submitted int

	// cancelFailures is the number of the cancel requests to fail
	cancelFailures int

	// historyDown fails the public funding trade requests
	historyDown bool

	// onSubmit is called after the exchange accepted an offer, before it responds
	onSubmit func()
}

func (a *mockAccount) row(id int64) []any {
	ms := time.Now().UnixMilli()
	return []any{
		id, testSymbol, ms, ms, a.offers[id], a.offers[id], "LIMIT", nil, nil, 0, "ACTIVE",
		nil, nil, nil, 0.0002, 2, 0, 0, nil, 0, nil,
	}
}

func (a *mockAccount) activeOffers() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.offers)
}

func (a *mockAccount) submittedOffers() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.submitted
}

func (a *mockAccount) transport() http.RoundTripper {
	reply := func(v any) (*http.Response, error) {
		return httptesting.BuildResponseJson(http.StatusOK, v), nil
	}

	transport := &httptesting.MockTransport{}
	transport.GET("/v2/trades/fUST/hist", func(req *http.Request) (*http.Response, error) {
		if a.historyDown {
			return nil, errors.New("connection reset")
		}

		if a.history != nil {
			return reply(a.history)
		}

		now := time.Now()
		return reply([][]any{
			{1, now.Add(-2 * time.Hour).UnixMilli(), 1000.0, 0.0002, 2},
			{2, now.Add(-time.Hour).UnixMilli(), 1000.0, 0.0002, 2},
		})
	})

	transport.POST("/v2/auth/r/wallets", func(req *http.Request) (*http.Response, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		available := 1000.0 - a.lent
		for _, amount := range a.offers {
			available -= amount
		}

		return reply([][]any{{"funding", "UST", 1000.0, 0, available, nil, nil}})
	})

	transport.POST("/v2/auth/r/funding/offers/fUST", func(req *http.Request) (*http.Response, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		rows := [][]any{}
		for id := range a.offers {
			rows = append(rows, a.row(id))
		}

		return reply(rows)
	})

	for path, entries := range map[string]*[][]any{"loans": &a.loans, "credits": &a.credits} {
		transport.POST("/v2/auth/r/funding/"+path+"/fUST", func(req *http.Request) (*http.Response, error) {
			return reply(append([][]any{}, *entries...))
		})
	}

	transport.POST("/v2/auth/w/funding/offer/submit", func(req *http.Request) (*http.Response, error) {
		var body struct {
			Amount fixedpoint.Value `json:"amount"`
			Rate   fixedpoint.Value `json:"rate"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}

		a.mu.Lock()
		a.nextID++
		id := a.nextID
		a.offers[id] = body.Amount.Float64()
		a.submitted++
		if a.offered == nil {
			a.offered = map[string]float64{}
		}
		a.offered[body.Rate.String()] += body.Amount.Float64()
		row := a.row(id)
		a.mu.Unlock()

		if a.onSubmit != nil {
			a.onSubmit()
		}

		return reply([]any{time.Now().UnixMilli(), "fon-req", nil, nil, row, nil, "SUCCESS", "ok"})
	})

	transport.POST("/v2/auth/w/funding/offer/cancel", func(req *http.Request) (*http.Response, error) {
		var body struct {
			ID int64 `json:"id"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}

		a.mu.Lock()
		defer a.mu.Unlock()
		if a.cancelFailures > 0 {
			a.cancelFailures--
			return nil, errors.New("connection reset")
		}

		row := a.row(body.ID)
		delete(a.offers, body.ID)
		return reply([]any{time.Now().UnixMilli(), "foc-req", nil, nil, row, nil, "SUCCESS", "ok"})
	})

	return transport
}

// start runs the strategy on the account, and returns the function that shuts it down like `bbgo run` does
func (a *mockAccount) start(t *testing.T, setups ...func(s *Strategy)) (shutdown func()) {
	limiter := bfxapi.GetPublicTradeHistoryBySymbolRequestLimiter
	limit := limiter.Limit()
	limiter.SetLimit(rate.Inf)
	t.Cleanup(func() { limiter.SetLimit(limit) })

	ex := bitfinex.New("key", "secret")
	ex.GetApiClient().HttpClient = &http.Client{Transport: a.transport()}

	s := &Strategy{
		Amount:                 fixedpoint.NewFromFloat(1000),
		MaxOfferAmount:         fixedpoint.NewFromFloat(250),
		CancelOffersOnShutdown: true,
	}
	require.NoError(t, s.Defaults())
	require.NoError(t, s.Validate())
	require.NoError(t, s.Initialize())
	for _, setup := range setups {
		setup(s)
	}

	ctx, cancel := context.WithCancel(bbgo.NewContextWithIsolation(context.Background(), bbgo.NewIsolation(nil)))
	t.Cleanup(cancel)

	session := &bbgo.ExchangeSession{Exchange: ex, UserDataStream: ex.NewStream()}
	session.ExchangeName = types.ExchangeBitfinex
	require.NoError(t, s.Run(ctx, nil, session))

	return func() {
		shutdownCtx, cancelShutdown := context.WithTimeout(bbgo.NewTodoContextWithExistingIsolation(ctx), 10*time.Second)
		defer cancelShutdown()
		bbgo.Shutdown(shutdownCtx)
		cancel()
	}
}

func TestStrategy_shutdownWhileSubmitting(t *testing.T) {
	accepted := make(chan struct{}, 100)
	account := &mockAccount{offers: map[int64]float64{}, onSubmit: func() {
		accepted <- struct{}{}
		time.Sleep(50 * time.Millisecond)
	}}

	shutdown := account.start(t)
	<-accepted
	shutdown()

	// wait for the offers that would still be submitted after the shutdown
	time.Sleep(500 * time.Millisecond)
	assert.Zero(t, account.activeOffers(), "no offer should be left after the shutdown")
}

func TestStrategy_shutdownRetriesCancel(t *testing.T) {
	account := &mockAccount{offers: map[int64]float64{}}
	shutdown := account.start(t)
	require.Eventually(t, func() bool { return account.submittedOffers() == 4 }, 5*time.Second, time.Millisecond)

	account.mu.Lock()
	account.cancelFailures = 1
	account.mu.Unlock()

	shutdown()
	assert.Zero(t, account.activeOffers())
}

func TestStrategy_startCancelsLeftoversFirst(t *testing.T) {
	// the offers left by a crash, the first attempt to cancel each of them fails
	account := &mockAccount{nextID: 2, offers: map[int64]float64{1: 200, 2: 200}, cancelFailures: 2}
	leftover := make(chan bool, 100)
	account.onSubmit = func() {
		account.mu.Lock()
		defer account.mu.Unlock()
		_, a := account.offers[1]
		_, b := account.offers[2]
		leftover <- a || b
	}

	shutdown := account.start(t)
	defer shutdown()

	select {
	case left := <-leftover:
		assert.False(t, left, "no offer should be placed before the leftovers are canceled")
	case <-time.After(5 * time.Second):
		t.Fatal("no offer is placed")
	}
}

func TestStrategy_rebalanceNeedsSyncedHistory(t *testing.T) {
	account := &mockAccount{offers: map[int64]float64{}, historyDown: true}
	shutdown := account.start(t, func(s *Strategy) {
		// the trades loaded before the exchange stopped responding
		s.trades = []FundingTrade{{ID: 1, Time: time.Now().Add(-time.Hour), Amount: 1000, Rate: 0.0002, Period: 2}}
	})
	time.Sleep(300 * time.Millisecond)
	shutdown()
	assert.Zero(t, account.submittedOffers(), "no offer should be placed on an outdated history")
}

func TestStrategy_restartCountsFilledOffers(t *testing.T) {
	account := &mockAccount{offers: map[int64]float64{}}
	shutdown := account.start(t)
	require.Eventually(t, func() bool { return account.submittedOffers() == 4 }, 5*time.Second, time.Millisecond)

	// an offer is filled right before the shutdown cancels the others
	account.mu.Lock()
	for id, amount := range account.offers {
		account.lent = amount
		delete(account.offers, id)
		break
	}
	lent := account.lent
	account.mu.Unlock()

	shutdown()
	require.Zero(t, account.activeOffers())

	// a new process has no record of the fill, only the wallet knows
	shutdown = account.start(t)
	defer shutdown()
	offered := func() (total float64) {
		account.mu.Lock()
		defer account.mu.Unlock()
		for _, amount := range account.offers {
			total += amount
		}
		return total
	}
	assert.Eventually(t, func() bool { return offered() > 0 && offered() >= 1000-lent-0.001 }, 5*time.Second, time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	assert.InDelta(t, 1000-lent, offered(), 0.001)
}

func loanRow(id int64, side int, amount, rate float64, period int) []any {
	ms := time.Now().UnixMilli()
	return []any{id, testSymbol, side, ms, ms, amount, nil, "ACTIVE", "FIXED", nil, nil, rate, period, ms, nil, 0, 0, nil, 0, nil, 0}
}

func TestStrategy_lentCountsInHighRateTier(t *testing.T) {
	now := time.Now()
	account := &mockAccount{
		offers: map[int64]float64{},
		history: [][]any{
			{1, now.Add(-2 * time.Hour).UnixMilli(), 1e6, 0.0002, 2},
			{2, now.Add(-time.Hour).UnixMilli(), 60000.0, 0.001, 120},
		},
		lent: 300,
		loans: [][]any{
			loanRow(1, 1, 150, 0.001, 120),
			loanRow(2, 1, 100, 0.0002, 2),   // the channel tier
			loanRow(3, -1, 500, 0.001, 120), // borrowed, not lent
		},
		credits: [][]any{append(loanRow(4, 0, 50, 0.001, 120), "tBTCUST")},
	}

	shutdown := account.start(t)
	defer shutdown()

	// the high rate tier holds 1000 * 0.4 = 400 at most, 200 of it is lent. The rest of the 700 idle goes to the channel.
	total := func() float64 {
		account.mu.Lock()
		defer account.mu.Unlock()
		return account.offered["0.001"] + account.offered["0.0002"]
	}
	require.Eventually(t, func() bool { return total() > 699.9 }, 5*time.Second, time.Millisecond)

	account.mu.Lock()
	defer account.mu.Unlock()
	assert.InDelta(t, 200, account.offered["0.001"], 1e-6)
	assert.InDelta(t, 500, account.offered["0.0002"], 1e-6)
}
