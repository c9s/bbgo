package autoborrow

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/sirupsen/logrus"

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

// statusFields are the figures of the budget for the repayment logs
func (b budgetToRepay) statusFields(est *interestEstimate) logrus.Fields {
	e, _ := b.evaluation(est)
	return logrus.Fields{
		"status":        e.Status(),
		"budget_usdt":   e.BudgetUSDT.String(),
		"realized_usdt": e.RealizedUSDT.String(),
		"month_usdt":    e.MonthUSDT.String(),
	}
}

// elapsedSince is the latency field of the repayment logs
func elapsedSince(start time.Time) logrus.Fields {
	return logrus.Fields{"elapsed": time.Since(start).String()}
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

const budgetRepaymentPrecision = 8

// fixedpointUnitsCeil returns the number of fixedpoint units, rounded up to
// budgetRepaymentPrecision decimal places, without multiplying fixedpoint values.
func fixedpointUnitsCeil(value fixedpoint.Value, scale *big.Int) (*big.Int, error) {
	r, ok := new(big.Rat).SetString(value.String())
	if !ok {
		return nil, fmt.Errorf("invalid fixedpoint value %q", value.String())
	}

	numerator := new(big.Int).Mul(r.Num(), scale)
	units, remainder := new(big.Int).QuoRem(numerator, r.Denom(), new(big.Int))
	if remainder.Sign() > 0 {
		units.Add(units, big.NewInt(1))
	}
	return units, nil
}

func fixedpointFromUnits(units, scale *big.Int) fixedpoint.Value {
	whole, fraction := new(big.Int), new(big.Int)
	whole.QuoRem(units, scale, fraction)
	return fixedpoint.MustNewFromString(fmt.Sprintf("%s.%0*d", whole.String(), budgetRepaymentPrecision, fraction.Int64()))
}

func projectedInterestSaving(
	borrowed, principal, projectedInterest, hourlyRate, price fixedpoint.Value, hours int,
) fixedpoint.Value {
	remaining := margininterest.ProjectInterest(borrowed.Sub(principal), hourlyRate, hours)
	return projectedInterest.Mul(price).Sub(remaining.Mul(price))
}

// principalForBudgetExcess finds the smallest 1e-8 principal repayment whose
// projected saving reaches excess. Comparing the actual projection at each
// step avoids both multiplication overflow and losses from fixedpoint division.
func principalForBudgetExcess(
	borrowed, maxPrincipal, projectedInterest, excess, hourlyRate, price fixedpoint.Value, hours int,
) (fixedpoint.Value, error) {
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(budgetRepaymentPrecision), nil)
	high, err := fixedpointUnitsCeil(maxPrincipal, scale)
	if err != nil {
		return fixedpoint.Zero, err
	}
	low := new(big.Int)
	one := big.NewInt(1)

	for new(big.Int).Sub(high, low).Cmp(one) > 0 {
		mid := new(big.Int).Add(low, high)
		mid.Rsh(mid, 1)
		principal := fixedpoint.Min(fixedpointFromUnits(mid, scale), maxPrincipal)
		saving := projectedInterestSaving(borrowed, principal, projectedInterest, hourlyRate, price, hours)
		if saving.Compare(excess) >= 0 {
			high = mid
		} else {
			low = mid
		}
	}

	principal := fixedpoint.Min(fixedpointFromUnits(high, scale), maxPrincipal)
	if saving := projectedInterestSaving(borrowed, principal, projectedInterest, hourlyRate, price, hours); saving.Compare(excess) < 0 {
		return fixedpoint.Zero, fmt.Errorf("repayment of %s only saves %s USDT, below the %s USDT excess",
			principal, saving, excess)
	}
	return principal, nil
}

// nextBudgetRepayment picks, among the debts of budget, the repayment that
// removes the most projected interest in USDT. Repayments settle outstanding
// interest first; only principal stops accruing.
func (w *interestEstimateWorker) nextBudgetRepayment(
	log logrus.FieldLogger, est *interestEstimate, debts types.BalanceMap, budget budgetToRepay, attempted map[string]fixedpoint.Value,
) (asset string, amount, saved fixedpoint.Value) {
	evaluation, ok := budget.evaluation(est)
	if !ok {
		return "", fixedpoint.Zero, fixedpoint.Zero
	}
	excess := evaluation.MonthUSDT.Sub(evaluation.BudgetUSDT)
	bestSaving := fixedpoint.Zero

	for _, a := range sortedKeys(debts) {
		if !budget.covers(a) {
			continue
		}

		b := debts[a]
		repay := fixedpoint.Min(b.Available, b.Debt())
		principal := repay.Sub(b.Interest)
		ap := est.Projection.Assets[a]
		assetLog := log.WithFields(logrus.Fields{
			"asset":     a,
			"available": b.Available.String(),
			"borrowed":  b.Borrowed.String(),
			"interest":  b.Interest.String(),
			"max_repay": repay.String(),
		})

		if _, stale := w.priceFailed[a]; stale {
			assetLog.Info("interest budget repay: skip candidate, stale price")
			continue
		}
		if before, tried := attempted[a]; tried && b.Debt().Compare(before) >= 0 {
			assetLog.WithField("debt_before", before.String()).
				Info("interest budget repay: skip candidate, debt did not fall after the last repayment")
			continue
		}
		if principal.Sign() <= 0 {
			assetLog.Info("interest budget repay: skip candidate, nothing left to repay principal")
			continue
		}
		if !ap.RateOK || !ap.PriceOK {
			assetLog.Info("interest budget repay: skip candidate, missing rate or price")
			continue
		}
		price, ok := margininterest.PriceOf(w.pricer, a)
		if !ok {
			assetLog.Info("interest budget repay: skip candidate, missing price")
			continue
		}
		saving := projectedInterestSaving(b.Borrowed, principal, ap.Interest, ap.HourlyRate, price, est.RemainingHours)
		assetLog.WithFields(logrus.Fields{
			"price":          price.String(),
			"hourly_rate":    ap.HourlyRate.String(),
			"max_saved_usdt": saving.String(),
		}).Info("interest budget repay: candidate")
		if saving.Compare(bestSaving) > 0 {
			amount = repay
			candidateSaving := saving
			if saving.Compare(excess) > 0 {
				principalToRepay, err := principalForBudgetExcess(
					b.Borrowed, principal, ap.Interest, excess, ap.HourlyRate, price, est.RemainingHours,
				)
				if err != nil {
					assetLog.WithError(err).Error("interest budget repay: unable to calculate capped repayment")
					continue
				}
				amount = fixedpoint.Min(repay, principalToRepay.Add(b.Interest))
				candidateSaving = projectedInterestSaving(
					b.Borrowed, principalToRepay, ap.Interest, ap.HourlyRate, price, est.RemainingHours,
				)
			}
			assetLog.WithField("repay_amount", amount.String()).
				WithField("saved_usdt", candidateSaving.String()).
				Debug("interest budget repay: selected candidate")
			asset, saved, bestSaving = a, candidateSaving, saving
		}
	}
	return asset, amount, saved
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
	w.logger.WithFields(logrus.Fields{
		"repayable":        repayable,
		"skipped_charged":  skipped,
		"remaining_hours":  est.RemainingHours,
		"month_total_usdt": est.MonthTotalUSDT.String(),
	}).Info("interest budget repay: pass start")
	defer func() {
		w.logger.WithFields(elapsedSince(passStart)).WithFields(logrus.Fields{
			"repayments":       repayments,
			"month_total_usdt": est.MonthTotalUSDT.String(),
		}).Info("interest budget repay: pass end")
	}()

	attempted := make(map[string]fixedpoint.Value)
	for _, budget := range budgetsToRepay(est) {
		if !budget.repayable(est) {
			continue
		}

		budgetStart := time.Now()
		log := w.logger.WithField("budget", budget.String())
		log.WithFields(budget.statusFields(est)).Info("interest budget repay: budget start")
		reason := w.repayBudget(ctx, log, est, budget, &debts, rates, charged, attempted, &repayments)
		log.WithFields(budget.statusFields(est)).WithFields(elapsedSince(budgetStart)).WithField("stop", reason).
			Info("interest budget repay: budget end")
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
	ctx context.Context, log logrus.FieldLogger, est *interestEstimate, budget budgetToRepay, debts *types.BalanceMap,
	rates types.MarginNextHourlyInterestRateMap, charged margininterest.Realized,
	attempted map[string]fixedpoint.Value, repayments *int,
) string {
	for round := 1; ; round++ {
		log := log.WithField("round", round)

		// The estimate may have spent minutes syncing history. Never spend a
		// cached balance, or assume a successful request eliminated its forecast.
		refreshStart := time.Now()
		account, err := w.session.UpdateAccount(ctx)
		if err != nil {
			log.WithError(err).WithFields(elapsedSince(refreshStart)).
				Error("interest budget repay: unable to update account, stop repaying")
			w.countError("account")
			return repayStopAccountFailed
		}
		refreshed := log.WithFields(elapsedSince(refreshStart))
		*debts = account.Balances().Debts()
		w.debtAssets = sortedKeys(*debts)
		w.cover(w.debtAssets)
		w.projectMonth(est, *debts, rates, charged)
		refreshed.WithFields(budget.statusFields(est)).Info("interest budget repay: account refreshed")
		if !budget.repayable(est) {
			return repayStopWithinBudget
		}

		asset, amount, saved := w.nextBudgetRepayment(log, est, *debts, budget, attempted)
		if asset == "" {
			return repayStopNothingToRepay
		}

		// Try an asset again only if the exchange confirms its debt fell.
		// A rejected or not-yet-visible repayment must not loop on the same debt.
		attempted[asset] = (*debts)[asset].Debt()
		repayment := log.WithFields(logrus.Fields{
			"asset":      asset,
			"amount":     amount.String(),
			"debt":       attempted[asset].String(),
			"saved_usdt": saved.String(),
		})
		repayment.Info("interest budget repay: repaying")
		repayStart := time.Now()
		err = w.repay(ctx, asset, amount)
		*repayments++
		if err != nil {
			repayment.WithError(err).WithFields(elapsedSince(repayStart)).Error("interest budget repay: repayment failed")
		} else {
			repayment.WithFields(elapsedSince(repayStart)).Info("interest budget repay: repayment sent")
		}
	}
}
