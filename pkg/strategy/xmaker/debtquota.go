package xmaker

import (
	"context"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/bbgo/sessionworker"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/risk"
)

type DebtQuotaWorker struct {
	logger logrus.FieldLogger

	leverage       fixedpoint.Value
	minMarginLevel fixedpoint.Value
	maxLeverage    fixedpoint.Value

	interval time.Duration
}

type DebtQuotaResult struct {
	AmountInQuote fixedpoint.Value

	DebtValue       fixedpoint.Value
	NetValueInUsd   fixedpoint.Value
	TotalValueInUsd fixedpoint.Value
	MarginLevel     fixedpoint.Value
}

func (w *DebtQuotaWorker) calculate(session *bbgo.ExchangeSession) *DebtQuotaResult {
	minMarginLevel := fixedpoint.NewFromFloat(1.01)

	accountValueCalculator := session.GetAccountValueCalculator()
	marketValue := accountValueCalculator.MarketValue()
	debtValueInUsd := accountValueCalculator.DebtValue()
	netValueInUsd := accountValueCalculator.NetValue()
	totalValue := accountValueCalculator.MarketValue()
	// marginInfoUpdater := session.GetMarginInfoUpdater()

	w.logger.Infof(
		"%s account net value in usd: %f, debt value in usd: %f, total value in usd: %f",
		session.Name,
		netValueInUsd.Float64(),
		debtValueInUsd.Float64(),
		marketValue.Float64(),
	)

	defaultMmr := risk.DefaultMaintenanceMarginRatio(w.leverage)
	debtCap := totalValue.Div(minMarginLevel).Div(defaultMmr)
	marginLevel := totalValue.Div(debtValueInUsd).Div(defaultMmr)
	debtQuota := debtCap.Sub(debtValueInUsd)

	w.logger.Infof(
		"%s account debtQuota=%f debtCap=%f, debtValueInUsd=%f minMarginLevel=%f currentMarginLevel=%f mmr=%f",
		session.Name,
		debtQuota.Float64(),
		debtCap.Float64(),
		debtValueInUsd.Float64(),
		minMarginLevel.Float64(),
		marginLevel.Float64(),
		defaultMmr.Float64(),
	)

	// preventing negative debt quota
	debtQuota = fixedpoint.Max(debtQuota, fixedpoint.Zero)

	if w.maxLeverage.Sign() > 0 {
		maximumValueInUsd := netValueInUsd.Mul(w.maxLeverage)
		leverageQuotaInUsd := maximumValueInUsd.Sub(debtValueInUsd)
		w.logger.Infof(
			"%s account maximum leveraged value in usd: %f (%f x), quota in usd: %f, min margin level quota: %f",
			session.Name,
			maximumValueInUsd.Float64(),
			w.maxLeverage.Float64(),
			leverageQuotaInUsd.Float64(),
			debtQuota.Float64(),
		)

		debtQuota = fixedpoint.Min(debtQuota, leverageQuotaInUsd)
	}

	return &DebtQuotaResult{
		AmountInQuote:   debtQuota,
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
