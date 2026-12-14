package autoborrow

import (
	"context"

	"github.com/c9s/bbgo/pkg/accounting/margininterest"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// needsBudgetRepayment reports whether a budget is over and repaying may bring
// it back. Interest already charged over the session budget cannot be repaid
// away, so it is alerted without repaying.
func (est *interestEstimate) needsBudgetRepayment() bool {
	if est.Budget != nil {
		if est.Budget.Exceeded {
			return false
		}
		if est.Budget.ProjectedExceeded {
			return true
		}
	}
	for _, b := range est.AssetBudgets {
		if isOverBudget(b.Status()) {
			return true
		}
	}
	return false
}

// nextBudgetRepayment picks, among the debts of the budgets that are over, the
// repayment that removes the most projected interest in USDT. Repayments settle
// outstanding interest first; only principal stops accruing.
func (w *interestEstimateWorker) nextBudgetRepayment(
	est *interestEstimate, debts types.BalanceMap, attempted map[string]fixedpoint.Value,
) (asset string, amount fixedpoint.Value) {
	sessionOver := est.Budget != nil && isOverBudget(est.Budget.Status())
	best := fixedpoint.Zero
	for _, a := range sortedKeys(debts) {
		if !sessionOver && !isOverBudget(est.AssetBudgets[a].Status()) {
			continue
		}
		if _, stale := w.priceFailed[a]; stale {
			continue
		}

		b := debts[a]
		if before, tried := attempted[a]; tried && b.Debt().Compare(before) >= 0 {
			continue
		}
		repay := fixedpoint.Min(b.Available, b.Debt())
		principal := repay.Sub(b.Interest)
		ap := est.Projection.Assets[a]
		if principal.Sign() <= 0 || !ap.RateOK || !ap.PriceOK {
			continue
		}
		price, ok := margininterest.PriceOf(w.pricer, a)
		if !ok {
			continue
		}
		remaining := margininterest.ProjectInterest(b.Borrowed.Sub(principal), ap.HourlyRate, est.RemainingHours)
		saved := ap.Interest.Mul(price).Sub(remaining.Mul(price))
		if saved.Compare(best) > 0 {
			asset, amount, best = a, repay, saved
		}
	}
	return asset, amount
}

// repayBudgets repays one debt at a time and re-evaluates the budgets from the
// refreshed account after each, until no budget is over or nothing left to
// repay reduces the interest.
func (w *interestEstimateWorker) repayBudgets(
	ctx context.Context, est *interestEstimate, debts types.BalanceMap, rates types.MarginNextHourlyInterestRateMap, charged margininterest.Realized,
) types.BalanceMap {
	attempted := make(map[string]fixedpoint.Value)
	for {
		// The estimate may have spent minutes syncing history. Never spend a
		// cached balance, or assume a successful request eliminated its forecast.
		account, err := w.session.UpdateAccount(ctx)
		if err != nil {
			w.logger.WithError(err).Error("interest budget: unable to update account, stop repaying")
			w.countError("account")
			return debts
		}
		debts = account.Balances().Debts()
		w.debtAssets = sortedKeys(debts)
		w.cover(w.debtAssets)
		w.projectMonth(est, debts, rates, charged)
		asset, amount := w.nextBudgetRepayment(est, debts, attempted)
		if asset == "" {
			return debts
		}

		// Try an asset again only if the exchange confirms its debt fell.
		// A rejected or not-yet-visible repayment must not loop on the same debt.
		attempted[asset] = debts[asset].Debt()
		w.logger.Infof("interest budget: repaying %s %s", amount, asset)
		if err := w.repay(ctx, asset, amount); err != nil {
			w.logger.WithError(err).Errorf("interest budget: could not repay %s %s", amount, asset)
		}
	}
}
