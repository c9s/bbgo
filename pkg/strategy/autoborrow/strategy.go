package autoborrow

import (
	"context"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/slack-go/slack"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/exchange/binance"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/livenote"
	"github.com/c9s/bbgo/pkg/slack/slackalert"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/currency"
)

const ID = "autoborrow"

var log = logrus.WithField("strategy", ID)

func init() {
	bbgo.RegisterStrategy(ID, &Strategy{})
}

/*
  - on: binance
    autoborrow:
    interval: 30m
    repayWhenDeposit: true

    # minMarginLevel for triggering auto borrow
    minMarginLevel: 1.5
    assets:

  - asset: ETH
    low: 3.0
    maxQuantityPerBorrow: 1.0
    maxTotalBorrow: 10.0

  - asset: USDT
    low: 1000.0
    maxQuantityPerBorrow: 100.0
    maxTotalBorrow: 10.0
*/

type MarginAssetConfig struct {
	Asset                string           `json:"asset"`
	Low                  fixedpoint.Value `json:"low"`
	MaxTotalBorrow       fixedpoint.Value `json:"maxTotalBorrow"`
	MaxQuantityPerBorrow fixedpoint.Value `json:"maxQuantityPerBorrow"`
	MinQuantityPerBorrow fixedpoint.Value `json:"minQuantityPerBorrow"`
	DebtRatio            fixedpoint.Value `json:"debtRatio"`
}

type MarginRepayAlertConfig struct {
	Slack *slackalert.SlackAlert `json:"slack,omitempty"`
}

type MarginHighInterestRateAlertConfig struct {
	Slack *slackalert.SlackAlert `json:"slack,omitempty"`

	Interval types.Duration `json:"interval"`

	MinDebtAmount fixedpoint.Value `json:"minDebtAmount"`

	MinAnnualInterestRate fixedpoint.Value `json:"minAnnualInterestRate"`
}

type Strategy struct {
	Interval             types.Interval   `json:"interval"`
	MinMarginLevel       fixedpoint.Value `json:"minMarginLevel"`
	MaxMarginLevel       fixedpoint.Value `json:"maxMarginLevel"`
	AutoRepayWhenDeposit bool             `json:"autoRepayWhenDeposit"`

	MarginLevelAlert *MarginLevelAlertConfig `json:"marginLevelAlert"`

	MarginRepayAlert *MarginRepayAlertConfig `json:"marginRepayAlert"`

	MarginHighInterestRateAlertConfig *MarginHighInterestRateAlertConfig `json:"marginHighInterestRateAlert"`

	Assets []MarginAssetConfig `json:"assets"`

	MarginAssetInfoCacheTTL types.Duration `json:"marginAssetInfoCacheTTL"`

	// InterestEstimate logs and exports the margin interest of the UTC calendar month (realized + projected)
	// and the projections over the next rolling months of 30 x 24 hours
	InterestEstimate *InterestEstimateConfig `json:"interestEstimate,omitempty"`

	// InterestBudgetAlert alerts when a budget of interestEstimate.budget is
	// exceeded or projected to be exceeded. It needs a budget.
	InterestBudgetAlert *InterestBudgetAlertConfig `json:"interestBudgetAlert,omitempty"`

	ExchangeSession *bbgo.ExchangeSession

	// Environment is injected; its MarginService provides the realized interest
	Environment *bbgo.Environment

	marginBorrowRepay types.MarginBorrowRepayService
	marginAssetInfo   marginAssetInfoCache
	logger            logrus.FieldLogger

	// activity holds today's activity note of each asset
	activity assetActivity

	// postLiveNote posts the activity notes, bbgo.PostLiveNote when nil
	postLiveNote func(obj livenote.Object, opts ...livenote.Option)
}

func (s *Strategy) ID() string {
	return ID
}

func (s *Strategy) Defaults() error {
	if s.MarginAssetInfoCacheTTL == 0 {
		s.MarginAssetInfoCacheTTL = types.Duration(30 * time.Minute)
	}
	return nil
}

// Validate checks the interest estimate config and the interest budget alert, if set
func (s *Strategy) Validate() error {
	if s.InterestEstimate != nil {
		if err := s.InterestEstimate.Validate(); err != nil {
			return err
		}
	}

	// an alert needs a budget to watch: do not ignore it silently
	if s.InterestBudgetAlert != nil && (s.InterestEstimate == nil || !s.InterestEstimate.hasBudget()) {
		return fmt.Errorf("interestBudgetAlert is set but no interest budget is, set interestEstimate.budget")
	}

	// repaying while still borrowing past the budget would borrow the repaid debt again
	if s.InterestBudgetAlert != nil && s.InterestBudgetAlert.RepayBeforeAlert && !s.InterestEstimate.limitsBorrow() {
		return fmt.Errorf("interestBudgetAlert.repayBeforeAlert requires interestEstimate.budget.limitBorrow")
	}

	return nil
}

func (s *Strategy) Initialize() error {
	s.logger = logrus.WithFields(logrus.Fields{
		"strategy": ID,
	})
	return nil
}

func (s *Strategy) Subscribe(session *bbgo.ExchangeSession) {
	markets := session.Markets()
	for _, asset := range s.Assets {
		if currency.IsFiatCurrency(asset.Asset) {
			continue
		}

		if market, ok := markets.FindPair(asset.Asset, currency.USDT); ok {
			session.Subscribe(types.KLineChannel, market.Symbol, types.SubscribeOptions{Interval: types.Interval5m})
		}
	}
}

func (s *Strategy) getAssetStringSlice() []string {
	var assets []string
	for _, a := range s.Assets {
		assets = append(assets, a.Asset)
	}
	return assets
}

func (s *Strategy) tryToRepayAnyDebt(ctx context.Context) {
	log.Infof("trying to repay any debt...")

	account, err := s.ExchangeSession.UpdateAccount(ctx)
	if err != nil {
		log.WithError(err).Errorf("can not update account")
		return
	}

	minMarginLevel := s.MinMarginLevel
	curMarginLevel := account.MarginLevel

	balances := account.Balances()
	for _, b := range balances {
		debt := b.Debt()

		if debt.Sign() <= 0 {
			continue
		}

		if b.Available.IsZero() {
			continue
		}

		toRepay := fixedpoint.Min(b.Available, debt)
		if toRepay.IsZero() {
			continue
		}

		s.commentAssetActivity(b.Currency, &MarginAction{
			Exchange:       s.ExchangeSession.ExchangeName,
			Action:         "Repay",
			Asset:          b.Currency,
			Amount:         toRepay,
			MarginLevel:    curMarginLevel,
			MinMarginLevel: minMarginLevel,
		}, nil)

		log.Infof("repaying %f %s", toRepay.Float64(), b.Currency)
		if err := s.marginBorrowRepay.RepayMarginAsset(context.Background(), b.Currency, toRepay); err != nil {
			log.WithError(err).Errorf("margin repay error")
		}

		if s.MarginRepayAlert != nil {
			bbgo.Notify(&RepaidAlert{
				SessionName:   s.ExchangeSession.Name,
				Asset:         b.Currency,
				Amount:        toRepay,
				SlackMentions: s.MarginRepayAlert.Slack.Mentions,
			})
		}

		return
	}
}

func (s *Strategy) reBalanceDebt(ctx context.Context) {
	log.Infof("rebalancing debt...")

	account, err := s.ExchangeSession.UpdateAccount(ctx)
	if err != nil {
		log.WithError(err).Errorf("can not update account")
		return
	}

	minMarginLevel := s.MinMarginLevel

	balances := account.Balances().NotZero()
	if len(balances) == 0 {
		log.Warn("balance is empty, skip repay")
		return
	}

	log.Infof("non-zero balances: %+v", balances)

	for _, marginAsset := range s.Assets {
		b, ok := balances[marginAsset.Asset]
		if !ok {
			continue
		}

		// debt / total
		debt := b.Debt()
		total := b.Total()

		debtRatio := debt.Div(total)

		if marginAsset.DebtRatio.IsZero() {
			marginAsset.DebtRatio = fixedpoint.One
		}

		if total.Compare(marginAsset.Low) <= 0 {
			log.Infof("%s total %f is less than margin asset low %f, skip early repay", marginAsset.Asset, total.Float64(), marginAsset.Low.Float64())
			continue
		}

		log.Infof("checking debtRatio: session = %s asset = %s, debt = %f, total = %f, debtRatio = %f", s.ExchangeSession.Name, marginAsset.Asset, debt.Float64(), total.Float64(), debtRatio.Float64())

		// if debt is greater than total, skip repay
		if debt.Compare(total) > 0 {
			log.Infof("%s debt %f is greater than total %f, skip early repay", marginAsset.Asset, debt.Float64(), total.Float64())
			continue
		}

		// if debtRatio is lesser, means that we have more spot, we should try to repay as much as we can
		if debtRatio.Compare(marginAsset.DebtRatio) > 0 {
			log.Infof("%s debt ratio %f is greater than min debt ratio %f, skip", marginAsset.Asset, debtRatio.Float64(), marginAsset.DebtRatio.Float64())
			continue
		}

		log.Infof("checking repayable balance: %+v", b)

		toRepay := debt

		if b.Available.IsZero() {
			log.Errorf("%s available balance is 0, can not repay, balance = %+v", marginAsset.Asset, b)
			continue
		}

		toRepay = fixedpoint.Min(toRepay, b.Available)

		if !marginAsset.Low.IsZero() {
			extra := b.Available.Sub(marginAsset.Low)
			if extra.Sign() > 0 {
				toRepay = fixedpoint.Min(extra, toRepay)
			}
		}

		if toRepay.Sign() <= 0 {
			log.Warnf("%s repay = %f, available = %f, borrowed = %f, can not repay",
				marginAsset.Asset,
				toRepay.Float64(),
				b.Available.Float64(),
				b.Borrowed.Float64())
			continue
		}

		log.Infof("%s repay %f", marginAsset.Asset, toRepay.Float64())

		s.commentAssetActivity(b.Currency, &MarginAction{
			Exchange:       s.ExchangeSession.ExchangeName,
			Action:         fmt.Sprintf("Repay for Debt Ratio %f < Minimal Debt Ratio %f", debtRatio.Float64(), marginAsset.DebtRatio.Float64()),
			Asset:          b.Currency,
			Amount:         toRepay,
			MarginLevel:    account.MarginLevel,
			MinMarginLevel: minMarginLevel,
		}, nil)

		if err := s.marginBorrowRepay.RepayMarginAsset(context.Background(), b.Currency, toRepay); err != nil {
			log.WithError(err).Errorf("margin repay error")
		}

		if s.MarginRepayAlert != nil {
			bbgo.Notify(&RepaidAlert{
				SessionName:   s.ExchangeSession.Name,
				Asset:         b.Currency,
				Amount:        toRepay,
				SlackMentions: s.MarginRepayAlert.Slack.Mentions,
			})
		}

		if accountUpdate, err2 := s.ExchangeSession.UpdateAccount(ctx); err2 != nil {
			log.WithError(err).Errorf("unable to update account")
		} else {
			account = accountUpdate
		}
	}
}

// repayRetryDelay is how long checkAndBorrow waits after each repay attempt
// before re-checking the margin level.
var repayRetryDelay = 5 * time.Second

func (s *Strategy) checkAndBorrow(ctx context.Context) {
	// the notes show the balance after all the repays and borrows of the run,
	// from the account the run queried last
	defer s.refreshAssetActivity()

	s.reBalanceDebt(ctx)

	if s.MinMarginLevel.IsZero() {
		return
	}

	account, err := s.ExchangeSession.UpdateAccount(ctx)
	if err != nil {
		log.WithError(err).Errorf("can not update account")
		return
	}

	minMarginLevel := s.MinMarginLevel

	log.Infof("%s: current margin level: %s, margin ratio: %s, margin tolerance: %s",
		s.ExchangeSession.Name,
		account.MarginLevel.String(),
		account.MarginRatio.String(),
		account.MarginTolerance.String(),
	)

	// if margin ratio is too low, do not borrow
	for maxTries := 5; account.MarginLevel.Compare(minMarginLevel) < 0 && maxTries > 0; maxTries-- {
		log.Infof("current margin level %f < min margin level %f, skip autoborrow", account.MarginLevel.Float64(), minMarginLevel.Float64())

		bbgo.Notify("Warning!!! %s Current Margin Level %f < Minimal Margin Level %f",
			s.ExchangeSession.Name,
			account.MarginLevel.Float64(),
			minMarginLevel.Float64(),
			account.Balances().Debts(),
		)

		s.tryToRepayAnyDebt(ctx)

		select {
		case <-ctx.Done():
			return
		case <-time.After(repayRetryDelay):
		}

		// update account info after the repay
		account, err = s.ExchangeSession.UpdateAccount(ctx)
		if err != nil {
			log.WithError(err).Errorf("can not update account")
			return
		}
	}

	// the repays above may not be enough to recover the margin level
	if account.MarginLevel.Compare(minMarginLevel) < 0 {
		log.Warnf("%s: margin level %f is still below min margin level %f after repaying, skip autoborrow",
			s.ExchangeSession.Name,
			account.MarginLevel.Float64(),
			minMarginLevel.Float64())
		return
	}

	balances := account.Balances()
	if len(balances) == 0 {
		log.Warn("balance is empty, skip autoborrow")
		return
	}

	for _, marginAsset := range s.Assets {
		if marginAsset.Low.IsZero() {
			log.Warnf("margin asset low balance is not set: %+v", marginAsset)
			continue
		}

		// an asset we have never held is a zero balance, so that every borrow limit below still applies to it
		b, ok := balances[marginAsset.Asset]
		if !ok {
			b = types.NewZeroBalance(marginAsset.Asset)
		}

		toBorrow := marginAsset.Low.Sub(b.Total())
		if toBorrow.Sign() < 0 {
			log.Infof("balance %f > low %f. no need to borrow asset %+v",
				b.Total().Float64(),
				marginAsset.Low.Float64(),
				marginAsset)
			continue
		}

		if !marginAsset.MaxQuantityPerBorrow.IsZero() {
			toBorrow = fixedpoint.Min(toBorrow, marginAsset.MaxQuantityPerBorrow)
		}

		if !marginAsset.MaxTotalBorrow.IsZero() {
			// check if we over borrow
			newTotalBorrow := toBorrow.Add(b.Borrowed)
			if newTotalBorrow.Compare(marginAsset.MaxTotalBorrow) > 0 {
				toBorrow = toBorrow.Sub(newTotalBorrow.Sub(marginAsset.MaxTotalBorrow))
				if toBorrow.Sign() < 0 {
					log.Warnf("margin asset %s is over borrowed, skip", marginAsset.Asset)
					continue
				}
			}
		}

		// the interest budgets of the session, when they limit borrowing: checked
		// before the exchange is asked, a refused borrow needs no query. The account
		// is read again after every borrow, so the debts of this run are counted.
		toBorrow = s.limitBorrowToBudget(marginAsset.Asset, toBorrow, account.Balances().Debts())
		if toBorrow.IsZero() {
			continue
		}

		maxBorrowable, err2 := s.marginBorrowRepay.QueryMarginAssetMaxBorrowable(ctx, marginAsset.Asset)
		if err2 != nil {
			s.logger.WithError(err2).Warnf("max borrowable query error")
			continue
		}

		if toBorrow.Compare(maxBorrowable) > 0 {
			s.commentAssetActivity(marginAsset.Asset, fmt.Sprintf("Trying to borrow %f %s, which is greater than the max borrowable amount %f, will adjust borrow amount to %f",
				toBorrow.Float64(),
				marginAsset.Asset,
				maxBorrowable.Float64(),
				maxBorrowable.Float64()), nil)

			toBorrow = fixedpoint.Min(maxBorrowable, toBorrow)
		}

		if toBorrow.IsZero() {
			continue
		}

		minBorrow := marginAsset.MinQuantityPerBorrow
		if service, ok := s.marginBorrowRepay.(types.MarginAssetInfoService); ok {
			info, err := s.marginAssetInfo.get(ctx, service, s.getAssetStringSlice(), marginAsset.Asset, time.Now(), s.MarginAssetInfoCacheTTL.Duration())
			if err != nil {
				s.logger.WithError(err).WithField("asset", marginAsset.Asset).Warn("margin asset information query failed, continuing with configured minimum borrow floor")
			} else {
				if !info.IsBorrowable {
					s.logger.WithField("asset", marginAsset.Asset).Warn("margin asset is not borrowable, skip autoborrow")
					continue
				}
				minBorrow = fixedpoint.Max(minBorrow, info.MinBorrow)
			}
		}

		if toBorrow.Compare(minBorrow) < 0 {
			log.WithFields(logrus.Fields{
				"asset":     marginAsset.Asset,
				"amount":    toBorrow.String(),
				"minBorrow": minBorrow.String(),
			}).Info("borrow amount below minimum, skip autoborrow")
			continue
		}

		s.commentAssetActivity(marginAsset.Asset, &MarginAction{
			Exchange:       s.ExchangeSession.ExchangeName,
			Action:         "Borrow",
			Asset:          marginAsset.Asset,
			Amount:         toBorrow,
			MarginLevel:    account.MarginLevel,
			MinMarginLevel: minMarginLevel,
		}, nil)
		log.Infof("sending borrow request %f %s", toBorrow.Float64(), marginAsset.Asset)
		if err := s.marginBorrowRepay.BorrowMarginAsset(ctx, marginAsset.Asset, toBorrow); err != nil {
			log.WithError(err).Errorf("borrow error")
			continue
		}

		// the borrow is charged once right away, and the budgets count that charge
		if limiter := interestBudgetLimiterOf(s.ExchangeSession); limiter != nil {
			limiter.borrowed(marginAsset.Asset, toBorrow)
		}

		// debt is changed, we need to update account
		account, err = s.ExchangeSession.UpdateAccount(ctx)
		if err != nil {
			log.WithError(err).Errorf("can not update account")
			return
		}
	}
}

// limitBorrowToBudget returns how much of quantity of asset the interest
// budgets of the session allow to borrow, given the debts the account has now.
// It is quantity when the session has no budget that limits borrowing.
func (s *Strategy) limitBorrowToBudget(asset string, quantity fixedpoint.Value, debts types.BalanceMap) fixedpoint.Value {
	limiter := interestBudgetLimiterOf(s.ExchangeSession)
	if limiter == nil {
		return quantity
	}

	allowed, limit := limiter.limit(asset, quantity, debts)

	// the borrow loop asks again on every run: the counter counts every time, the
	// log says a limit once, when it changes
	changed := limiter.changed(asset, limit)
	if !limit.limited() {
		if changed {
			s.logger.WithField("asset", asset).Info("borrow is no longer limited by the interest budget")
		}
		return allowed
	}

	interestBudgetBorrowLimitedMetrics.WithLabelValues(
		s.ExchangeSession.Name, s.ExchangeSession.ExchangeName.String(), asset, string(limit.Reason),
	).Inc()

	if !changed {
		return allowed
	}

	entry := s.logger.WithFields(logrus.Fields{
		"asset":   asset,
		"amount":  quantity.String(),
		"allowed": allowed.String(),
		"reason":  string(limit.Reason),
		"budget":  limit.Budget,
	})

	// a budget that is used up is the limit doing its job. A limit that cannot
	// be computed is a fault of the estimate, and it stops every borrow under it.
	switch limit.Reason {
	case borrowLimitUnknown, borrowLimitNoEstimate:
		entry.Warn("borrow refused: the interest budget is not known")
	default:
		entry.Info("borrow limited by the interest budget")
	}

	return allowed
}

func (s *Strategy) run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	s.checkAndBorrow(ctx)
	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			s.checkAndBorrow(ctx)

		}
	}
}

func (s *Strategy) handleBalanceUpdate(balances types.BalanceMap) {
	if s.MinMarginLevel.IsZero() {
		return
	}

	if s.ExchangeSession.GetAccount().MarginLevel.Compare(s.MinMarginLevel) > 0 {
		return
	}

	for _, b := range balances {
		if b.Available.IsZero() && b.Borrowed.IsZero() {
			continue
		}
	}
}

func (s *Strategy) handleBinanceBalanceUpdateEvent(event *binance.BalanceUpdateEvent) {
	account := s.ExchangeSession.GetAccount()

	s.commentAssetActivity(event.Asset, event, account)

	delta := event.Delta

	// ignore outflow
	if delta.Sign() < 0 {
		return
	}

	minMarginLevel := s.MinMarginLevel
	curMarginLevel := account.MarginLevel

	// margin repay/borrow also trigger this update event
	if curMarginLevel.Compare(minMarginLevel) > 0 {
		return
	}

	if b, ok := account.Balance(event.Asset); ok {
		if b.Available.IsZero() {
			return
		}

		debt := b.Debt()
		if debt.IsZero() {
			return
		}

		toRepay := fixedpoint.Min(debt, b.Available)
		if toRepay.IsZero() {
			return
		}

		s.commentAssetActivity(b.Currency, &MarginAction{
			Exchange:       s.ExchangeSession.ExchangeName,
			Action:         "Repay",
			Asset:          b.Currency,
			Amount:         toRepay,
			MarginLevel:    curMarginLevel,
			MinMarginLevel: minMarginLevel,
		}, account)

		if err := s.marginBorrowRepay.RepayMarginAsset(context.Background(), event.Asset, toRepay); err != nil {
			log.WithError(err).Errorf("margin repay error")
		}
	}
}

type MarginAction struct {
	Exchange       types.ExchangeName `json:"exchange"`
	Action         string             `json:"action"`
	Asset          string             `json:"asset"`
	Amount         fixedpoint.Value   `json:"amount"`
	MarginLevel    fixedpoint.Value   `json:"marginLevel"`
	MinMarginLevel fixedpoint.Value   `json:"minMarginLevel"`
}

func (a *MarginAction) SlackAttachment() slack.Attachment {
	return slack.Attachment{
		Title: fmt.Sprintf("%s %s %s", a.Action, a.Amount, a.Asset),
		Color: "warning",
		Fields: []slack.AttachmentField{
			{
				Title: "Exchange",
				Value: a.Exchange.String(),
				Short: true,
			},
			{
				Title: "Action",
				Value: a.Action,
				Short: true,
			},
			{
				Title: "Asset",
				Value: a.Asset,
				Short: true,
			},
			{
				Title: "Amount",
				Value: a.Amount.String(),
				Short: true,
			},
			{
				Title: "Current Margin Level",
				Value: a.MarginLevel.String(),
				Short: true,
			},
			{
				Title: "Min Margin Level",
				Value: a.MinMarginLevel.String(),
				Short: true,
			},
		},
	}
}

// This strategy simply spent all available quote currency to buy the symbol whenever kline gets closed
func (s *Strategy) Run(ctx context.Context, orderExecutor bbgo.OrderExecutor, session *bbgo.ExchangeSession) error {
	if s.MinMarginLevel.IsZero() {
		log.Warnf("%s: minMarginLevel is 0, you should configure this minimal margin ratio for controlling the liquidation risk", session.Name)
	}

	s.ExchangeSession = session

	s.logger = logrus.WithFields(logrus.Fields{
		"strategy": ID,
		"session":  s.ExchangeSession.Name,
		"exchange": s.ExchangeSession.ExchangeName,
	})

	if !session.Margin {
		log.Warnf("session %s is not margin enabled, skip autoborrow strategy", session.Name)
		return nil
	}

	marginBorrowRepay, ok := session.Exchange.(types.MarginBorrowRepayService)
	if !ok {
		return fmt.Errorf("exchange %s does not implement types.MarginBorrowRepayService", session.Name)
	}

	s.marginBorrowRepay = marginBorrowRepay

	if s.AutoRepayWhenDeposit {
		binanceStream, ok := session.UserDataStream.(*binance.Stream)
		if ok {
			binanceStream.OnBalanceUpdateEvent(s.handleBinanceBalanceUpdateEvent)
		} else {
			session.UserDataStream.OnBalanceUpdate(s.handleBalanceUpdate)
		}
	}

	if s.MarginLevelAlert != nil && !s.MarginLevelAlert.MinMargin.IsZero() {
		go s.marginLevelAlertWorker(ctx, s.MarginLevelAlert)
	}

	if s.MarginHighInterestRateAlertConfig != nil {
		go newMarginHighInterestRateWorker(s, s.MarginHighInterestRateAlertConfig).Run(ctx)
	}

	if cfg := s.InterestEstimate; cfg != nil && cfg.Interval.Duration() > 0 {
		worker := newInterestEstimateWorker(s, session, cfg)
		worker.repay = marginBorrowRepay.RepayMarginAsset
		worker.syncedStore = bbgo.GetIsolationFromContext(ctx).GetPersistenceService().
			NewStore(syncedStoreNamespace, session.ExchangeName.String(), session.Name)
		release, err := worker.claimBudget()
		if err != nil {
			return err
		}

		go func() {
			defer release()
			worker.Run(ctx)
		}()
	}

	go s.run(ctx, s.Interval.Duration())
	return nil
}

func (s *Strategy) postLiveNoteMessage(obj livenote.Object, alert *slackalert.SlackAlert, msgf string, args ...any) {
	log.Infof(msgf, args...)

	if alert == nil {
		return
	}

	bbgo.PostLiveNote(obj,
		livenote.Channel(alert.Channel),
		livenote.Comment(fmt.Sprintf(msgf, args...)),
	)
}
