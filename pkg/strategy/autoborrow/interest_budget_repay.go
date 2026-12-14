package autoborrow

import (
	"context"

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

// repayBudgets goes through every budget. A budget whose charged interest is
// over is skipped: repaying cannot undo it. Any other budget that is projected
// over is repaid one debt at a time, rechecked from the refreshed account after
// each, until it is back within the budget or nothing left reduces its interest.
func (w *interestEstimateWorker) repayBudgets(
	ctx context.Context, est *interestEstimate, debts types.BalanceMap, rates types.MarginNextHourlyInterestRateMap, charged margininterest.Realized,
) types.BalanceMap {
	attempted := make(map[string]fixedpoint.Value)
	for _, budget := range budgetsToRepay(est) {
		for budget.repayable(est) {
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
			if !budget.repayable(est) {
				break
			}

			asset, amount := w.nextBudgetRepayment(est, debts, budget, attempted)
			if asset == "" {
				break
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
	return debts
}
