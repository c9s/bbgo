package xmaker

import (
	"context"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/bbgo/sessionworker"
	"github.com/c9s/bbgo/pkg/fixedpoint"
)

const debtQuotaWorkerID = "debt-quota"

// DebtQuotaWorker publishes the account values of a session. The worker is shared by
// every strategy instance using the session, so it must not hold any instance's limits;
// consumers apply their own limits with DebtQuotaResult.Quota.
type DebtQuotaWorker struct {
	logger logrus.FieldLogger

	interval time.Duration
}

type DebtQuotaResult struct {
	DebtValue       fixedpoint.Value
	NetValueInUsd   fixedpoint.Value
	TotalValueInUsd fixedpoint.Value
	MarginLevel     fixedpoint.Value
}

// Quota returns how much more debt (in USD) the account can take.
//
// margin level = (equity + debt) / debt, so the largest debt that keeps the margin
// level at or above minMarginLevel is equity / (minMarginLevel - 1).
// Each positive max leverage limits the debt to equity * leverage.
// The smallest limit applies. Without any valid limit, the quota is zero.
func (r *DebtQuotaResult) Quota(minMarginLevel fixedpoint.Value, maxLeverages ...fixedpoint.Value) fixedpoint.Value {
	equity := r.NetValueInUsd
	if equity.Sign() <= 0 {
		return fixedpoint.Zero
	}

	var debtCaps []fixedpoint.Value
	if minMarginLevel.Compare(fixedpoint.One) > 0 {
		debtCaps = append(debtCaps, equity.Div(minMarginLevel.Sub(fixedpoint.One)))
	}

	for _, maxLeverage := range maxLeverages {
		if maxLeverage.Sign() > 0 {
			debtCaps = append(debtCaps, equity.Mul(maxLeverage))
		}
	}

	if len(debtCaps) == 0 {
		return fixedpoint.Zero
	}

	debtCap := debtCaps[0]
	for _, c := range debtCaps[1:] {
		debtCap = fixedpoint.Min(debtCap, c)
	}

	return fixedpoint.Max(debtCap.Sub(r.DebtValue), fixedpoint.Zero)
}

func (w *DebtQuotaWorker) calculate(session *bbgo.ExchangeSession) *DebtQuotaResult {
	accountValueCalculator := session.GetAccountValueCalculator()
	debtValueInUsd := accountValueCalculator.DebtValue()
	netValueInUsd := accountValueCalculator.NetValue()
	totalValue := accountValueCalculator.MarketValue()

	marginLevel, err := accountValueCalculator.MarginLevel()
	if err != nil {
		w.logger.WithError(err).Warnf("unable to calculate the margin level of session %s", session.Name)
	}

	w.logger.Infof(
		"%s account net value in usd: %f, debt value in usd: %f, total value in usd: %f, margin level: %f",
		session.Name,
		netValueInUsd.Float64(),
		debtValueInUsd.Float64(),
		totalValue.Float64(),
		marginLevel.Float64(),
	)

	return &DebtQuotaResult{
		DebtValue:       debtValueInUsd,
		NetValueInUsd:   netValueInUsd,
		TotalValueInUsd: totalValue,
		MarginLevel:     marginLevel,
	}
}

func (w *DebtQuotaWorker) Run(ctx context.Context, sesWorker *sessionworker.Handle) {
	session := sesWorker.Session()

	if w.interval == 0 {
		w.interval = 5 * time.Second
	}

	w.logger = w.logger.WithFields(logrus.Fields{
		"worker":   "debt_quota",
		"session":  session.Name,
		"exchange": session.ExchangeName,
	})

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			rst := w.calculate(session)
			sesWorker.SetValue(rst)
		}
	}
}
