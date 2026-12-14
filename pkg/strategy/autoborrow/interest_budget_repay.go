package autoborrow

import (
	"context"
	"fmt"
	"time"

	"github.com/c9s/bbgo/pkg/accounting/margininterest"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// budgetToRepay is the session budget when asset is empty, else the budget of asset
type budgetToRepay struct {
	asset string
}

func (b budgetToRepay) evaluation(est *interestEstimate) (margininterest.BudgetEvaluation, bool) {
	if b.asset == "" {
		if est.Budget == nil {
			return margininterest.BudgetEvaluation{}, false
		}
		return *est.Budget, true
	}
	e, ok := est.AssetBudgets[b.asset]
	return e, ok
}

// repayable reports whether repaying can bring the budget back: it is projected
// over, while the interest already charged is not
func (b budgetToRepay) repayable(est *interestEstimate) bool {
	e, ok := b.evaluation(est)
	return ok && e.Status() == margininterest.BudgetStatusProjectedExceeded
}

func (b budgetToRepay) String() string {
	if b.asset == "" {
		return sessionBudgetName
	}
	return b.asset
}

// describe formats the budget for the repayment logs
func (b budgetToRepay) describe(est *interestEstimate) string {
	e, _ := b.evaluation(est)
	return fmt.Sprintf("budget=%s status=%s budget_usdt=%s realized_usdt=%s month_usdt=%s",
		b, e.Status(), e.BudgetUSDT, e.RealizedUSDT, e.MonthUSDT)
}

func (b budgetToRepay) covers(asset string) bool {
	return b.asset == "" || b.asset == asset
}

// budgetsToRepay lists the session budget and then every asset budget
func budgetsToRepay(est *interestEstimate) []budgetToRepay {
	out := []budgetToRepay{{}}
	for _, asset := range sortedKeys(est.AssetBudgets) {
		out = append(out, budgetToRepay{asset: asset})
	}
	return out
}

// nextBudgetRepayment picks, among the debts of budget, the repayment that
// removes the most projected interest in USDT. Repayments settle outstanding
// interest first; only principal stops accruing.
func (w *interestEstimateWorker) nextBudgetRepayment(
	est *interestEstimate, debts types.BalanceMap, budget budgetToRepay, attempted map[string]fixedpoint.Value,
) (asset string, amount fixedpoint.Value) {
	best := fixedpoint.Zero
	for _, a := range sortedKeys(debts) {
		if !budget.covers(a) {
			continue
		}

		b := debts[a]
		repay := fixedpoint.Min(b.Available, b.Debt())
		principal := repay.Sub(b.Interest)
		ap := est.Projection.Assets[a]
		candidate := fmt.Sprintf("budget=%s asset=%s available=%s borrowed=%s interest=%s repay=%s",
			budget, a, b.Available, b.Borrowed, b.Interest, repay)

		if _, stale := w.priceFailed[a]; stale {
			w.logger.Infof("interest budget repay: skip candidate, stale price: %s", candidate)
			continue
		}
		if before, tried := attempted[a]; tried && b.Debt().Compare(before) >= 0 {
			w.logger.Infof("interest budget repay: skip candidate, debt did not fall after the last repayment: %s debt_before=%s", candidate, before)
			continue
		}
		if principal.Sign() <= 0 {
			w.logger.Infof("interest budget repay: skip candidate, nothing left to repay principal: %s", candidate)
			continue
		}
		if !ap.RateOK || !ap.PriceOK {
			w.logger.Infof("interest budget repay: skip candidate, missing rate or price: %s", candidate)
			continue
		}
		price, ok := margininterest.PriceOf(w.pricer, a)
		if !ok {
			w.logger.Infof("interest budget repay: skip candidate, missing price: %s", candidate)
			continue
		}
		remaining := margininterest.ProjectInterest(b.Borrowed.Sub(principal), ap.HourlyRate, est.RemainingHours)
		saved := ap.Interest.Mul(price).Sub(remaining.Mul(price))
		w.logger.Infof("interest budget repay: candidate: %s price=%s hourly_rate=%s saved_usdt=%s",
			candidate, price, ap.HourlyRate, saved)
		if saved.Compare(best) > 0 {
			asset, amount, best = a, repay, saved
		}
	}
	return asset, amount
}

// repayBudgets goes through every budget. A budget whose charged interest is
// over is skipped: repaying cannot undo it. Any other budget that is projected
// over is repaid one debt at a time, rechecked from the refreshed account after
// each, until it is back within the budget or nothing left reduces its interest.
//
// It runs rarely, so it logs every step: enough to replay a pass and its latency.
func (w *interestEstimateWorker) repayBudgets(
	ctx context.Context, est *interestEstimate, debts types.BalanceMap, rates types.MarginNextHourlyInterestRateMap, charged margininterest.Realized,
) types.BalanceMap {
	var repayable, skipped []string
	for _, budget := range budgetsToRepay(est) {
		if budget.repayable(est) {
			repayable = append(repayable, budget.String())
		} else if e, ok := budget.evaluation(est); ok && e.Exceeded {
			skipped = append(skipped, budget.String())
		}
	}
	if len(repayable) == 0 {
		return debts
	}

	passStart := time.Now()
	repayments := 0
	w.logger.Infof("interest budget repay: pass start: session=%s repayable=%v skipped_charged=%v month_total_usdt=%s remaining_hours=%d",
		w.session.Name, repayable, skipped, est.MonthTotalUSDT, est.RemainingHours)
	defer func() {
		w.logger.Infof("interest budget repay: pass end: session=%s repayments=%d month_total_usdt=%s elapsed=%s",
			w.session.Name, repayments, est.MonthTotalUSDT, time.Since(passStart))
	}()

	attempted := make(map[string]fixedpoint.Value)
	for _, budget := range budgetsToRepay(est) {
		if !budget.repayable(est) {
			continue
		}

		budgetStart := time.Now()
		w.logger.Infof("interest budget repay: budget start: %s", budget.describe(est))
		reason := w.repayBudget(ctx, est, budget, &debts, rates, charged, attempted, &repayments)
		w.logger.Infof("interest budget repay: budget end: %s stop=%q elapsed=%s",
			budget.describe(est), reason, time.Since(budgetStart))
		if reason == repayStopAccountFailed {
			return debts
		}
	}
	return debts
}

// why repayBudget stopped repaying a budget
const (
	repayStopWithinBudget   = "within budget"
	repayStopNothingToRepay = "nothing left reduces interest"
	repayStopAccountFailed  = "account update failed"
)

// repayBudget repays the debts of budget until it stops, and returns why it stopped
func (w *interestEstimateWorker) repayBudget(
	ctx context.Context, est *interestEstimate, budget budgetToRepay, debts *types.BalanceMap,
	rates types.MarginNextHourlyInterestRateMap, charged margininterest.Realized,
	attempted map[string]fixedpoint.Value, repayments *int,
) string {
	for {
		// The estimate may have spent minutes syncing history. Never spend a
		// cached balance, or assume a successful request eliminated its forecast.
		refreshStart := time.Now()
		account, err := w.session.UpdateAccount(ctx)
		refreshElapsed := time.Since(refreshStart)
		if err != nil {
			w.logger.WithError(err).Errorf("interest budget repay: unable to update account, stop repaying: budget=%s elapsed=%s",
				budget, refreshElapsed)
			w.countError("account")
			return repayStopAccountFailed
		}
		*debts = account.Balances().Debts()
		w.debtAssets = sortedKeys(*debts)
		w.cover(w.debtAssets)
		w.projectMonth(est, *debts, rates, charged)
		w.logger.Infof("interest budget repay: account refreshed: %s elapsed=%s", budget.describe(est), refreshElapsed)
		if !budget.repayable(est) {
			return repayStopWithinBudget
		}

		asset, amount := w.nextBudgetRepayment(est, *debts, budget, attempted)
		if asset == "" {
			return repayStopNothingToRepay
		}

		// Try an asset again only if the exchange confirms its debt fell.
		// A rejected or not-yet-visible repayment must not loop on the same debt.
		attempted[asset] = (*debts)[asset].Debt()
		repayment := fmt.Sprintf("budget=%s asset=%s amount=%s debt=%s", budget, asset, amount, attempted[asset])
		w.logger.Infof("interest budget repay: repaying: %s", repayment)
		repayStart := time.Now()
		err = w.repay(ctx, asset, amount)
		*repayments++
		if err != nil {
			w.logger.WithError(err).Errorf("interest budget repay: repayment failed: %s elapsed=%s", repayment, time.Since(repayStart))
		} else {
			w.logger.Infof("interest budget repay: repayment sent: %s elapsed=%s", repayment, time.Since(repayStart))
		}
	}
}
