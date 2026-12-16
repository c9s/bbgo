package autoborrow

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/accounting/margininterest"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/livenote"
	"github.com/c9s/bbgo/pkg/slack/slackalert"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

const testBTC = "BTC"

type budgetComment struct {
	alertID string
	message string
}

// fakeBudgetNotifier records what the alerter posts
type fakeBudgetNotifier struct {
	updates  []*InterestBudgetAlert
	comments []budgetComment
}

func (f *fakeBudgetNotifier) Update(alert *InterestBudgetAlert) {
	f.updates = append(f.updates, alert)
}

func (f *fakeBudgetNotifier) Comment(alert *InterestBudgetAlert, message string) {
	f.comments = append(f.comments, budgetComment{alert.AlertID, message})
}

func (f *fakeBudgetNotifier) messages() []string {
	out := make([]string, 0, len(f.comments))
	for _, c := range f.comments {
		out = append(out, c.message)
	}
	return out
}

// withBudgetAlerter gives the worker an alerter that posts to the returned fake.
// Its alert ids are alert-1, alert-2, ...
func withBudgetAlerter(w *interestEstimateWorker) *fakeBudgetNotifier {
	notifier := &fakeBudgetNotifier{}
	seq := 0
	w.budgetAlerter = &interestBudgetAlerter{
		session:  w.session,
		notifier: notifier,
		newID: func() string {
			seq++
			return fmt.Sprintf("alert-%d", seq)
		},
	}
	w.budgetAlerter.reset()
	return notifier
}

func ethRow(day int, interest string) types.MarginInterestValuation {
	return valuedRow("ETH", interest, "3000", time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC))
}

func TestInterestBudgetAlert_NothingIsPostedWithinTheBudget(t *testing.T) {
	w := newAssetBudgetWorker(t, &fakeHistoryStore{}, map[string]string{"USDT": "600", "ETH": "20"})
	notifier := withBudgetAlerter(w)

	w.tick(context.Background())
	w.tick(context.Background())

	assert.Empty(t, notifier.updates)
	assert.Empty(t, notifier.comments)
}

// The alert opens when a budget goes over, follows every tick, and comments a status change once
func TestInterestBudgetAlert_OpensAndFollowsTheStatus(t *testing.T) {
	// ETH: 10 borrowed projects 11.19 USDT to the month end
	history := &fakeHistoryStore{rows: []types.MarginInterestValuation{ethRow(2, "0.001")}}
	w := newAssetBudgetWorker(t, history, map[string]string{"USDT": "600", "ETH": "20"})
	notifier := withBudgetAlerter(w)

	// 3 realized + 11.19 = 14.19 of 20: within
	w.tick(context.Background())
	require.Empty(t, notifier.updates)

	// 12 realized + 11.19 = 23.19: projected to go over
	history.rows = append(history.rows, ethRow(3, "0.003"))
	w.tick(context.Background())

	require.Len(t, notifier.updates, 1)
	alert := notifier.updates[0]
	assert.Equal(t, "alert-1", alert.AlertID)
	assert.Equal(t, w.session.Name, alert.SessionName)
	assert.Equal(t, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), alert.Month)
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "⚠️")
	assert.Contains(t, notifier.comments[0].message, w.session.Name)
	assert.Contains(t, notifier.comments[0].message, "ETH budget is projected_exceeded")
	// USDT is within its budget: it is not named as over
	assert.NotContains(t, notifier.comments[0].message, "USDT budget is")

	// the same status again: the live note follows, nothing new is said
	w.tick(context.Background())
	assert.Len(t, notifier.updates, 2)
	assert.Len(t, notifier.comments, 1)

	// 21 realized: over for good
	history.rows = append(history.rows, ethRow(4, "0.003"))
	w.tick(context.Background())
	assert.Len(t, notifier.updates, 3)
	require.Len(t, notifier.comments, 2)
	assert.Equal(t, "ETH budget is exceeded (was projected_exceeded)", notifier.comments[1].message)

	// every post is on the same live note
	for _, u := range notifier.updates {
		assert.Equal(t, "alert-1", u.AlertID)
	}
	for _, c := range notifier.comments {
		assert.Equal(t, "alert-1", c.alertID)
	}
}

// The alert lists every budget of the session: the session first, then the assets
func TestInterestBudgetAlert_ListsEveryBudget(t *testing.T) {
	history := &fakeHistoryStore{rows: []types.MarginInterestValuation{ethRow(2, "0.004")}}
	// ETH: 12 + 11.19 = 23.19 of 20; session: 23.19 + 0.373 = 23.563 of 100
	w := newAssetBudgetWorker(t, history, map[string]string{"USDT": "600", "ETH": "20"})
	w.config.Budget.MonthlyUSDT = Number(100)
	notifier := withBudgetAlerter(w)

	w.tick(context.Background())

	require.Len(t, notifier.updates, 1)
	alert := notifier.updates[0]
	require.Len(t, alert.Budgets, 3)
	assert.Equal(t, "Session budget", alert.Budgets[0].Subject)
	assert.Equal(t, "ETH budget", alert.Budgets[1].Subject)
	assert.Equal(t, "USDT budget", alert.Budgets[2].Subject)
	assert.Equal(t, margininterest.BudgetStatusOK, alert.Budgets[0].Budget.Status())
	assert.Equal(t, margininterest.BudgetStatusProjectedExceeded, alert.Budgets[1].Budget.Status())

	attachment := alert.SlackAttachment()
	assert.Equal(t, "Interest Budget Alert: "+w.session.Name+" session", attachment.Title)
	assert.Contains(t, attachment.Text, "1 of 3 interest budgets are over (2026-11)")
	assert.Equal(t, "warning", attachment.Color)

	values := map[string]string{}
	for _, f := range attachment.Fields {
		values[f.Title] = f.Value
	}
	assert.Equal(t, w.session.Name, values["Session"])
	assert.Equal(t, "ok: 23.56 / 100.00 USDT, realized 12.00", values["Session budget"])
	assert.Equal(t, "projected_exceeded: 23.19 / 20.00 USDT, realized 12.00", values["ETH budget"])
	assert.Equal(t, "ok: 0.37 / 600.00 USDT, realized 0.00", values["USDT budget"])
	assert.Equal(t, "💸 1 of 3 interest budgets are over (2026-11)\nUpdated at 2026-11-15 10:20:00 UTC", attachment.Text)
}

// The message is edited in place and keeps the time of its first post, so it
// says when its figures were last updated: the time of each tick
func TestInterestBudgetAlert_SaysWhenItWasUpdated(t *testing.T) {
	// 0.373 USDT is projected
	w := newBudgetWorker(t, "0.2", &fakeHistoryStore{})
	notifier := withBudgetAlerter(w)
	now := testNow
	w.now = func() time.Time { return now }

	w.tick(context.Background())
	now = testNow.Add(5 * time.Minute)
	w.tick(context.Background())

	require.Len(t, notifier.updates, 2)
	assert.Equal(t, testNow, notifier.updates[0].UpdatedAt)
	assert.Equal(t, now, notifier.updates[1].UpdatedAt)
	assert.Contains(t, notifier.updates[0].SlackAttachment().Text, "\nUpdated at 2026-11-15 10:20:00 UTC")
	assert.Contains(t, notifier.updates[1].SlackAttachment().Text, "\nUpdated at 2026-11-15 10:25:00 UTC")

	// the update is not a status change: nothing more is said in the thread
	require.Len(t, notifier.comments, 1)
}

// The notifier comments every changed field of a compared object in the
// thread, and the update time changes on every tick: the alert is not compared
func TestInterestBudgetAlert_UpdateDoesNotCompareTheObject(t *testing.T) {
	n := &liveNoteBudgetNotifier{slack: &slackalert.SlackAlert{Channel: "C1", Mentions: []string{"<@U1>"}, Pin: true}}

	opts := n.updateOptions()

	require.Len(t, opts, 3)
	for _, opt := range opts {
		_, compares := opt.(*livenote.OptionCompare)
		assert.False(t, compares)
	}
	assert.Empty(t, (&liveNoteBudgetNotifier{}).updateOptions())
}

// An alert without an update time does not claim one
func TestInterestBudgetAlert_TextWithoutUpdateTime(t *testing.T) {
	alert := &InterestBudgetAlert{SessionName: "s", Month: testNow}
	assert.NotContains(t, alert.SlackAttachment().Text, "Updated at")
}

func TestInterestBudgetAlert_AttachmentColor(t *testing.T) {
	line := func(subject, realized, month string) interestBudgetLine {
		return interestBudgetLine{
			Subject: subject,
			Budget:  margininterest.EvaluateBudget(Number(100), Number(realized), Number(month), true),
		}
	}

	within := &InterestBudgetAlert{SessionName: "s", Month: testNow, Budgets: []interestBudgetLine{line("ETH", "10", "50")}}
	assert.Equal(t, "good", within.SlackAttachment().Color)
	assert.Contains(t, within.SlackAttachment().Text, "✅")

	projected := &InterestBudgetAlert{SessionName: "s", Month: testNow, Budgets: []interestBudgetLine{
		line("ETH", "10", "50"), line("USDT", "10", "150"),
	}}
	assert.Equal(t, "warning", projected.SlackAttachment().Color)

	exceeded := &InterestBudgetAlert{SessionName: "s", Month: testNow, Budgets: []interestBudgetLine{
		line("ETH", "10", "150"), line("USDT", "110", "150"),
	}}
	assert.Equal(t, "danger", exceeded.SlackAttachment().Color)
	assert.Contains(t, exceeded.SlackAttachment().Text, "2 of 2")
}

// When nothing is over any more the alert is resolved, and the next one is a new message
func TestInterestBudgetAlert_ResolvesAndStartsANewAlert(t *testing.T) {
	account := newTestAccount(Number(10), debtBalance("USDT", fixedpoint.Zero, Number(1000)))
	rates := &fakeRateService{rates: map[string]string{"USDT": "0.000001"}}
	w := newTestInterestWorker(t, account, rates, &fakeHistoryStore{}, configured("USDT")...)
	// 0.373 USDT is projected
	w.config.Budget = &InterestBudgetConfig{MonthlyUSDT: Number("0.2")}
	notifier := withBudgetAlerter(w)

	w.tick(context.Background())
	require.Len(t, notifier.updates, 1)
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "Session budget is projected_exceeded")

	// the rate drops: 0.0373 is projected, within the budget again
	rates.rates["USDT"] = "0.0000001"
	w.tick(context.Background())

	// the live note is updated to its final state, then resolved
	require.Len(t, notifier.updates, 2)
	assert.Equal(t, margininterest.BudgetStatusOK, notifier.updates[1].Budgets[0].Budget.Status())
	assert.Equal(t, "good", notifier.updates[1].SlackAttachment().Color)
	require.Len(t, notifier.comments, 3)
	assert.Equal(t, "Session budget is ok (was projected_exceeded)", notifier.comments[1].message)
	assert.Contains(t, notifier.comments[2].message, "✅")
	assert.Equal(t, "alert-1", notifier.comments[2].alertID)

	// within the budget: nothing more is posted
	w.tick(context.Background())
	assert.Len(t, notifier.updates, 2)
	assert.Len(t, notifier.comments, 3)

	// over again: a new alert, not an update of the resolved one
	rates.rates["USDT"] = "0.000001"
	w.tick(context.Background())
	require.Len(t, notifier.updates, 3)
	assert.Equal(t, "alert-2", notifier.updates[2].AlertID)
	require.Len(t, notifier.comments, 4)
	assert.Contains(t, notifier.comments[3].message, "⚠️")
	assert.Equal(t, "alert-2", notifier.comments[3].alertID)
}

// A failed query makes the realized interest disappear and the status unknown.
// That is not the budget being fine again, so the alert stays open.
func TestInterestBudgetAlert_UnknownDoesNotResolveAnOpenAlert(t *testing.T) {
	history := &fakeHistoryStore{rows: []types.MarginInterestValuation{
		usdtRow(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), "5"),
	}}
	w := newBudgetWorker(t, "1", history)
	notifier := withBudgetAlerter(w)

	w.tick(context.Background())
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "Session budget is exceeded")

	history.queryErr = errors.New("db down")
	est := w.tick(context.Background())
	require.Equal(t, margininterest.BudgetStatusUnknown, est.Budget.Status())
	require.Len(t, notifier.comments, 2)
	assert.Equal(t, "Session budget is unknown (was exceeded)", notifier.comments[1].message)

	history.queryErr = nil
	w.tick(context.Background())
	require.Len(t, notifier.comments, 3)
	assert.Equal(t, "Session budget is exceeded (was unknown)", notifier.comments[2].message)

	// never resolved, and still the same alert
	for _, m := range notifier.messages() {
		assert.NotContains(t, m, "✅")
	}
	assert.Equal(t, "alert-1", notifier.updates[len(notifier.updates)-1].AlertID)
}

// An incomplete estimate alone does not raise the alert
func TestInterestBudgetAlert_UnknownDoesNotOpenAnAlert(t *testing.T) {
	history := &fakeHistoryStore{queryErr: errors.New("db down")}
	w := newBudgetWorker(t, "10", history)
	notifier := withBudgetAlerter(w)

	est := w.tick(context.Background())

	assert.Equal(t, margininterest.BudgetStatusUnknown, est.Budget.Status())
	assert.Empty(t, notifier.updates)
	assert.Empty(t, notifier.comments)
}

// A new month is a new alert: the message of the past month keeps its last state
func TestInterestBudgetAlert_ANewMonthIsANewAlert(t *testing.T) {
	history := &fakeHistoryStore{rows: []types.MarginInterestValuation{
		usdtRow(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), "5"),
	}}
	// December projects 1000 x 743 x 0.000001 = 0.743
	w := newBudgetWorker(t, "0.5", history)
	notifier := withBudgetAlerter(w)

	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	w.now = func() time.Time { return now }

	w.tick(context.Background())
	require.Len(t, notifier.updates, 1)
	assert.Equal(t, "alert-1", notifier.updates[0].AlertID)
	assert.Equal(t, margininterest.BudgetStatusExceeded, notifier.updates[0].Budgets[0].Budget.Status())

	now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w.tick(context.Background())

	// November is not resolved; December opens its own alert
	for _, m := range notifier.messages() {
		assert.NotContains(t, m, "✅")
	}
	require.Len(t, notifier.updates, 2)
	december := notifier.updates[1]
	assert.Equal(t, "alert-2", december.AlertID)
	assert.Equal(t, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), december.Month)
	assert.Equal(t, margininterest.BudgetStatusProjectedExceeded, december.Budgets[0].Budget.Status())
	require.Len(t, notifier.comments, 2)
	assert.Contains(t, notifier.comments[1].message, "⚠️")
	assert.Equal(t, "alert-2", notifier.comments[1].alertID)
}

// A month that starts within the budget posts nothing after an exceeded month
func TestInterestBudgetAlert_ANewMonthWithinTheBudgetIsQuiet(t *testing.T) {
	history := &fakeHistoryStore{rows: []types.MarginInterestValuation{
		usdtRow(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), "5"),
	}}
	w := newBudgetWorker(t, "1", history)
	notifier := withBudgetAlerter(w)

	now := time.Date(2026, 11, 30, 23, 59, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	w.tick(context.Background())
	require.Len(t, notifier.updates, 1)

	now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w.tick(context.Background())

	assert.Len(t, notifier.updates, 1)
	assert.Len(t, notifier.comments, 1)
}

func TestInterestBudgetAlertConfig_Validate(t *testing.T) {
	interval := types.Duration(5 * time.Minute)
	alert := &InterestBudgetAlertConfig{Slack: &slackalert.SlackAlert{Channel: "c"}}

	// an alert without a budget is an error, not a silent no-op
	for name, s := range map[string]*Strategy{
		"no estimate":   {InterestBudgetAlert: alert},
		"no budget":     {InterestBudgetAlert: alert, InterestEstimate: &InterestEstimateConfig{Interval: interval}},
		"a zero budget": {InterestBudgetAlert: alert, InterestEstimate: &InterestEstimateConfig{Interval: interval, Budget: &InterestBudgetConfig{}}},
	} {
		err := s.Validate()
		require.Error(t, err, name)
		assert.True(t, strings.Contains(err.Error(), "interestBudgetAlert"), name)
	}

	withSession := &Strategy{
		InterestBudgetAlert: alert,
		InterestEstimate:    &InterestEstimateConfig{Interval: interval, Budget: &InterestBudgetConfig{MonthlyUSDT: Number(1000)}},
	}
	assert.NoError(t, withSession.Validate())

	withAsset := &Strategy{
		Assets:              configured("ETH"),
		InterestBudgetAlert: alert,
		InterestEstimate: &InterestEstimateConfig{Interval: interval, Budget: &InterestBudgetConfig{
			Assets: map[string]fixedpoint.Value{"ETH": Number(300)},
		}},
	}
	assert.NoError(t, withAsset.Validate())

	repay := &InterestBudgetAlertConfig{Slack: alert.Slack, RepayBeforeAlert: true}
	err := (&Strategy{InterestBudgetAlert: repay, InterestEstimate: withSession.InterestEstimate}).Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "repayBeforeAlert requires interestEstimate.budget.limitBorrow")
	assert.NoError(t, (&Strategy{InterestBudgetAlert: repay, InterestEstimate: &InterestEstimateConfig{
		Interval: interval, Budget: &InterestBudgetConfig{MonthlyUSDT: Number(1000), LimitBorrow: true},
	}}).Validate())

	// a budget without an alert is fine: it is still reported
	assert.NoError(t, (&Strategy{InterestEstimate: withSession.InterestEstimate}).Validate())
}

// The worker has an alerter only when the alert is configured
func TestInterestBudgetAlert_WorkerHasAnAlerterOnlyWhenConfigured(t *testing.T) {
	build := func(alert *InterestBudgetAlertConfig) *interestEstimateWorker {
		account := newTestAccount(Number(10))
		s := newTestStrategy(t, account, newFakeMarginBorrowRepayService(nil), configured("USDT")...)
		s.InterestBudgetAlert = alert
		s.ExchangeSession.Name = fmt.Sprintf("test-%d", sessionSeq.Add(1))
		return newInterestEstimateWorker(s, s.ExchangeSession, &InterestEstimateConfig{
			Interval: types.Duration(5 * time.Minute),
			Budget:   &InterestBudgetConfig{MonthlyUSDT: Number(1000)},
		})
	}

	assert.Nil(t, build(nil).budgetAlerter)

	w := build(&InterestBudgetAlertConfig{Slack: &slackalert.SlackAlert{Channel: "c", Mentions: []string{"<@U1>"}}})
	require.NotNil(t, w.budgetAlerter)
	assert.NotEmpty(t, w.budgetAlerter.alertID)
	notifier, ok := w.budgetAlerter.notifier.(*liveNoteBudgetNotifier)
	require.True(t, ok)
	assert.Equal(t, "c", notifier.slack.Channel)
}

// Ten hourly charges remain: each unit of USDT, ETH and BTC principal costs
// 0.1, 1 and 2 USDT respectively. Their total projections rank USDT, ETH, BTC;
// what available funds can actually eliminate ranks BTC (30), ETH (22), USDT (5).
func newRepaymentTestWorker(t *testing.T, budget *InterestBudgetConfig, charged string) (*interestEstimateWorker, *fakeBudgetNotifier, *types.Account) {
	t.Helper()
	usdt := debtBalance("USDT", Number(50), Number(1000))
	usdt.Locked = Number(1000)
	eth := debtBalance("ETH", Number(62), Number(60))
	eth.Interest = Number(40)
	btc := debtBalance(testBTC, Number(20), Number(15))
	btc.Interest = Number(1)
	account := newTestAccount(Number(10), usdt, eth, btc)
	history := &fakeHistoryStore{}
	if charged != "" {
		history.rows = []types.MarginInterestValuation{usdtRow(testNow, charged)}
	}
	rates := &fakeRateService{rates: map[string]string{"USDT": "0.01", "ETH": "0.001", testBTC: "0.0002"}}
	w := newTestInterestWorker(t, account, rates, history)
	w.now = func() time.Time { return time.Date(2026, 11, 30, 13, 30, 0, 0, time.UTC) }
	w.pricer = testPrices(map[string]string{"ETH": "100", testBTC: "1000"})
	w.config.Budget = budget
	w.budgetAlerter = newInterestBudgetAlerter(w.session, &InterestBudgetAlertConfig{RepayBeforeAlert: true})
	notifier := &fakeBudgetNotifier{}
	w.budgetAlerter.notifier = notifier
	return w, notifier, account
}

func TestBudgetRepayment_RanksAvoidableInterestAndStopsAtBudget(t *testing.T) {
	w, notifier, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(160)}, "")
	var calls []string
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		require.Empty(t, notifier.updates)
		require.Equal(t, testBTC, asset)
		require.Equal(t, Number(16), amount) // 15 principal + 1 interest, not all 20 available
		calls = append(calls, asset)
		account.SetBalance(asset, debtBalance(asset, Number(4), fixedpoint.Zero))
		return nil
	}
	est := w.tick(context.Background())
	require.Equal(t, []string{testBTC}, calls)
	assert.Equal(t, Number(160), est.Budget.MonthUSDT)
	assert.Equal(t, margininterest.BudgetStatusOK, est.Budget.Status())
	assert.Empty(t, notifier.updates)
}

func TestBudgetRepayment_CapsRepaymentToBudgetExcessBeforeBorrowing(t *testing.T) {
	ctx := context.Background()
	w, notifier, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(170), BufferRatio: Number("0.02")}, "")
	prices := map[string]string{"ETH": "100", testBTC: "1000"}
	w.pricer = testPrices(prices)
	withBorrowLimit(w)
	release, err := w.claimBudget()
	require.NoError(t, err)
	t.Cleanup(release)

	service := newFakeMarginBorrowRepayService(map[string]fixedpoint.Value{testBTC: Number(1000)})
	strategy := newTestStrategy(t, account, service, MarginAssetConfig{Asset: testBTC, Low: Number(20)})
	strategy.ExchangeSession = w.session

	var repaid fixedpoint.Value
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		require.Equal(t, testBTC, asset)
		repaid = amount
		balance := account.Balances()[asset]
		principal := amount.Sub(balance.Interest)
		balance.Available = balance.Available.Sub(amount)
		balance.Borrowed = balance.Borrowed.Sub(principal)
		balance.Interest = fixedpoint.Zero
		account.SetBalance(asset, balance)
		return nil
	}

	est := w.tick(ctx)
	assert.InDelta(t, 11, repaid.Float64(), 1e-5) // 1 interest + 10 principal saves the 20 USDT excess
	assert.Equal(t, Number(170), est.Budget.MonthUSDT)

	strategy.checkAndBorrow(ctx)
	assert.Empty(t, service.borrowed, "the zero budget headroom must prevent borrowing back")

	// The price dip leaves 0.10 USDT free, inside the 3.40 USDT reserve.
	prices[testBTC] = "990"
	est = w.tick(ctx)
	assert.Equal(t, Number("169.9"), est.Budget.MonthUSDT)
	assert.Equal(t, margininterest.BudgetStatusOK, est.Budget.Status())
	assert.Empty(t, notifier.updates)
	strategy.checkAndBorrow(ctx)
	assert.Empty(t, service.borrowed)
	assert.Equal(t, 1.0, borrowLimitedCount(t, w.session.Name, testBTC, borrowLimitBuffer))
}

func TestPrincipalForBudgetExcess(t *testing.T) {
	tests := []struct {
		name, borrowed, excess, hourlyRate string
	}{
		{name: "large balance", borrowed: "10000000", excess: "10000", hourlyRate: "0.003"},
		{name: "fractional excess", borrowed: "15", excess: "0.00000001", hourlyRate: "2"},
	}
	quantum := Number("0.00000001")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			borrowed := Number(tt.borrowed)
			excess := Number(tt.excess)
			rate := Number(tt.hourlyRate)
			price := fixedpoint.One
			projectedInterest := margininterest.ProjectInterest(borrowed, rate, 1)

			principal, err := principalForBudgetExcess(borrowed, borrowed, projectedInterest, excess, rate, price, 1)
			require.NoError(t, err)
			saving := projectedInterestSaving(borrowed, principal, projectedInterest, rate, price, 1)
			assert.GreaterOrEqual(t, saving.Compare(excess), 0)
			assert.LessOrEqual(t, principal.Compare(borrowed), 0)

			previous := principal.Sub(quantum)
			if previous.Sign() >= 0 {
				assert.Less(t, projectedInterestSaving(borrowed, previous, projectedInterest, rate, price, 1).Compare(excess), 0)
			}
		})
	}

	t.Run("large fractional principal", func(t *testing.T) {
		borrowed := largeFractionalRepaymentTestPrincipal()
		rate := Number("0.003")
		projectedInterest := margininterest.ProjectInterest(borrowed, rate, 1)
		excess := projectedInterest

		units, err := fixedpointUnits(borrowed, big.NewInt(100_000_000))
		require.NoError(t, err)
		roundTrip, err := fixedpointFromUnits(units, big.NewInt(100_000_000))
		require.NoError(t, err)
		assert.Zero(t, roundTrip.Compare(borrowed))

		principal, err := principalForBudgetExcess(borrowed, borrowed, projectedInterest, excess, rate, fixedpoint.One, 1)
		require.NoError(t, err)
		assert.LessOrEqual(t, principal.Compare(borrowed), 0)
		assert.GreaterOrEqual(t,
			projectedInterestSaving(borrowed, principal, projectedInterest, rate, fixedpoint.One, 1).Compare(excess), 0)
	})

	t.Run("large scientific notation ceiling", func(t *testing.T) {
		borrowed := largeScientificRepaymentTestPrincipal()
		scale := big.NewInt(100_000_000)
		units, err := fixedpointUnits(borrowed, scale)
		require.NoError(t, err)
		roundTrip, err := fixedpointFromUnits(units, scale)
		require.NoError(t, err)
		assert.Zero(t, roundTrip.Compare(borrowed))

		rate := Number("0.003")
		projectedInterest := margininterest.ProjectInterest(borrowed, rate, 1)
		principal, err := principalForBudgetExcess(
			borrowed, borrowed, projectedInterest, projectedInterest, rate, fixedpoint.One, 1,
		)
		require.NoError(t, err)
		assert.LessOrEqual(t, principal.Compare(borrowed), 0)
		assert.GreaterOrEqual(t,
			projectedInterestSaving(borrowed, principal, projectedInterest, rate, fixedpoint.One, 1).Compare(projectedInterest), 0)
	})
}

func TestBudgetRepayment_PreservesCachedStalePricesDuringReprojection(t *testing.T) {
	w, _, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(168)}, "")
	w.queryPrice = func(_ context.Context, asset string) error {
		if asset == testBTC {
			return errors.New("price unavailable")
		}
		return nil
	}

	var repaid []string
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		repaid = append(repaid, asset)
		require.Equal(t, "ETH", asset)
		require.Equal(t, Number(62), amount)
		account.SetBalance(asset, debtBalance(asset, fixedpoint.Zero, Number(38)))
		return nil
	}

	est := w.tick(context.Background())
	assert.Equal(t, []string{"ETH"}, repaid)
	assert.Equal(t, []string{testBTC}, est.StalePrice)
	assert.Equal(t, Number(30), est.Projection.Assets[testBTC].USDT)
	assert.Equal(t, margininterest.BudgetStatusUnknown, est.Budget.Status())
}

func TestBudgetRepayment_UsesOnePriceSnapshotForProjectionAndCap(t *testing.T) {
	w, _, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(185)}, "")
	priceCalls := 0
	w.pricer = func(asset string) (fixedpoint.Value, bool) {
		if asset == testBTC {
			priceCalls++
			switch priceCalls {
			case 1:
				return Number(2000), true
			case 2:
				return Number(1000), true
			default:
				return Number(500), true
			}
		}
		return Number(100), true
	}

	var repaid fixedpoint.Value
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		require.Equal(t, testBTC, asset)
		repaid = amount
		balance := account.Balances()[asset]
		principal := amount.Sub(balance.Interest)
		balance.Available = balance.Available.Sub(amount)
		balance.Borrowed = balance.Borrowed.Sub(principal)
		balance.Interest = fixedpoint.Zero
		account.SetBalance(asset, balance)
		return nil
	}

	est := w.tick(context.Background())
	assert.GreaterOrEqual(t, priceCalls, 3)
	assert.InDelta(t, 3.5, repaid.Float64(), 1e-5) // refreshed price leaves 5 USDT excess
	assert.Equal(t, Number("172.5"), est.Budget.MonthUSDT)
}

func TestNextBudgetRepaymentKeepsSelectedCandidateWhenCapFails(t *testing.T) {
	budgetEvaluation := margininterest.EvaluateBudget(Number(100), fixedpoint.Zero, Number(110), true)
	w := &interestEstimateWorker{pricer: testPrices(map[string]string{"AAA": "1", "ZZZ": "1"})}
	est := &interestEstimate{
		Budget:         &budgetEvaluation,
		RemainingHours: 1,
		Projection: margininterest.Projection{Assets: map[string]margininterest.AssetProjection{
			"AAA": {Asset: "AAA", HourlyRate: Number("0.2"), RateOK: true, Interest: Number(20), PriceOK: true},
			"ZZZ": {Asset: "ZZZ", HourlyRate: fixedpoint.One, RateOK: true, Interest: fixedpoint.PosInf, PriceOK: true},
		}},
	}
	debts := types.BalanceMap{
		"AAA": debtBalance("AAA", Number(100), Number(100)),
		"ZZZ": debtBalance("ZZZ", fixedpoint.PosInf, fixedpoint.PosInf),
	}

	asset, amount, saved := w.nextBudgetRepayment(
		logrus.New(), est, debts, budgetToRepay{}, map[string]fixedpoint.Value{}, w.pricer,
	)
	assert.Equal(t, "AAA", asset)
	assert.InDelta(t, 50, amount.Float64(), 1e-6)
	assert.Equal(t, Number(10), saved)
}

func TestBudgetRepayment_ReranksFromRefreshedBalances(t *testing.T) {
	w, notifier, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(120)}, "")
	var calls []string
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		require.Empty(t, notifier.updates)
		calls = append(calls, asset)
		switch asset {
		case testBTC:
			account.SetBalance(asset, debtBalance(asset, Number(4), fixedpoint.Zero))
			// More USDT became available: it now saves 50, more than ETH's 22.
			account.SetBalance("USDT", debtBalance("USDT", Number(500), Number(1000)))
		case "USDT":
			require.InDelta(t, 400, amount.Float64(), 1e-6)
			account.SetBalance("USDT", debtBalance("USDT", Number(100), Number(600)))
		default:
			t.Fatalf("unexpected repayment of %s", asset)
		}
		return nil
	}
	est := w.tick(context.Background())
	assert.Equal(t, []string{testBTC, "USDT"}, calls)
	assert.Equal(t, Number(120), est.Budget.MonthUSDT)
	assert.Empty(t, notifier.comments)
}

func TestBudgetRepayment_AlertsOnlyForResidualAssetBreach(t *testing.T) {
	budget := &InterestBudgetConfig{MonthlyUSDT: Number(200), Assets: map[string]fixedpoint.Value{"ETH": Number(37)}}
	w, notifier, account := newRepaymentTestWorker(t, budget, "")
	var calls []string
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		require.Empty(t, notifier.updates)
		require.Equal(t, "ETH", asset)
		require.Equal(t, Number(62), amount)
		calls = append(calls, asset)
		account.SetBalance("ETH", debtBalance("ETH", fixedpoint.Zero, Number(38)))
		return nil
	}
	w.tick(context.Background())
	assert.Equal(t, []string{"ETH"}, calls)
	require.Len(t, notifier.updates, 1)
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "ETH budget is projected_exceeded")
	assert.NotContains(t, notifier.comments[0].message, "Session budget")
	assert.Equal(t, Number(38), notifier.updates[0].Budgets[1].Budget.MonthUSDT)
}

func TestBudgetRepayment_ChargedOverBudgetAlertsWithoutRepaying(t *testing.T) {
	w, notifier, _ := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(10)}, "11")
	w.repay = func(context.Context, string, fixedpoint.Value) error {
		t.Fatal("repayment cannot undo charged interest")
		return nil
	}
	w.tick(context.Background())
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "Session budget is exceeded")
}

func TestBudgetRepayment_SkipsChargedBudgetAndRepaysTheOthers(t *testing.T) {
	budget := &InterestBudgetConfig{MonthlyUSDT: Number(171), Assets: map[string]fixedpoint.Value{"USDT": Number(10)}}
	w, notifier, account := newRepaymentTestWorker(t, budget, "11")
	var calls []string
	w.repay = func(_ context.Context, asset string, _ fixedpoint.Value) error {
		require.Empty(t, notifier.updates)
		calls = append(calls, asset)
		account.SetBalance(asset, debtBalance(asset, Number(4), fixedpoint.Zero))
		return nil
	}
	est := w.tick(context.Background())
	assert.Equal(t, []string{testBTC}, calls, "the session budget is repaid; the charged USDT budget is not")
	assert.Equal(t, margininterest.BudgetStatusOK, est.Budget.Status())
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "USDT budget is exceeded")
	assert.NotContains(t, notifier.comments[0].message, "Session budget")
}

func TestBudgetRepayment_FailedRepaymentDoesNotPreventTheNext(t *testing.T) {
	w, notifier, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(168)}, "")
	var calls []string
	w.repay = func(_ context.Context, asset string, _ fixedpoint.Value) error {
		calls = append(calls, asset)
		if asset == testBTC {
			return errors.New("repayment rejected")
		}
		require.Equal(t, "ETH", asset)
		account.SetBalance("ETH", debtBalance("ETH", fixedpoint.Zero, Number(38)))
		return nil
	}
	w.tick(context.Background())
	assert.Equal(t, []string{testBTC, "ETH"}, calls)
	assert.Empty(t, notifier.updates)
}

func TestBudgetRepayment_UsesFundsStillAvailableAfterPartialRepayment(t *testing.T) {
	budget := &InterestBudgetConfig{Assets: map[string]fixedpoint.Value{"ETH": Number(38)}}
	w, notifier, account := newRepaymentTestWorker(t, budget, "")
	var amounts []fixedpoint.Value
	w.repay = func(_ context.Context, asset string, amount fixedpoint.Value) error {
		require.Equal(t, "ETH", asset)
		amounts = append(amounts, amount)
		if len(amounts) == 1 {
			// Only 50 was applied: 40 interest, 10 principal. The remaining
			// 12 available can still eliminate the last 12 USDT of excess.
			account.SetBalance(asset, debtBalance(asset, Number(12), Number(50)))
		} else {
			account.SetBalance(asset, debtBalance(asset, fixedpoint.Zero, Number(38)))
		}
		return nil
	}
	w.tick(context.Background())
	assert.Equal(t, []fixedpoint.Value{Number(62), Number(12)}, amounts)
	assert.Empty(t, notifier.updates)
}

func TestBudgetRepayment_AccountUpdateFailureStopsRepayingAndAlerts(t *testing.T) {
	w, notifier, account := newRepaymentTestWorker(t, &InterestBudgetConfig{MonthlyUSDT: Number(160)}, "")
	ex := mocks.NewMockExchange(gomock.NewController(t))
	ex.EXPECT().QueryAccount(gomock.Any()).Return(account, nil).Times(2)
	ex.EXPECT().QueryAccount(gomock.Any()).Return(nil, errors.New("account query failed"))
	w.session.Exchange = ex
	var calls []string
	w.repay = func(_ context.Context, asset string, _ fixedpoint.Value) error {
		calls = append(calls, asset)
		return nil
	}
	w.tick(context.Background())
	assert.Equal(t, []string{testBTC}, calls)
	require.Len(t, notifier.comments, 1)
	assert.Contains(t, notifier.comments[0].message, "Session budget is projected_exceeded")
}
