package xfundingv2

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/datasource/coinmarketcap"
	"github.com/c9s/bbgo/pkg/exchange/binance"
	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/c9s/bbgo/pkg/exchange/okex"
	"github.com/c9s/bbgo/pkg/exchange/okex/okexapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/interact"
	"github.com/c9s/bbgo/pkg/profile/timeprofile"
	"github.com/c9s/bbgo/pkg/risk/circuitbreaker"
	"github.com/c9s/bbgo/pkg/slack/slackalert"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"
)

const ID = "xfundingv2"

func init() {
	bbgo.RegisterStrategy(ID, &Strategy{})
}

// The futures service is looked up with a type assertion at startup,
// so check here that Binance still implements it.
var _ FuturesService = (*binance.Exchange)(nil)

type CriticalErrorConfig struct {
	MaxRemainingNotional fixedpoint.Value `json:"maxRemainingNotional"`
	MaxFundingRateFlip   fixedpoint.Value `json:"maxFundingRateFlip"`
	MaxMoqDeviation      fixedpoint.Value `json:"maxMoqDeviation"`
	MaxQuoteDeviation    fixedpoint.Value `json:"maxQuoteDeviation"`
}

func (c *CriticalErrorConfig) Defaults() {
	if c.MaxRemainingNotional.IsZero() {
		c.MaxRemainingNotional = fixedpoint.NewFromInt(500)
	}
	if c.MaxFundingRateFlip.IsZero() {
		c.MaxFundingRateFlip = fixedpoint.NewFromFloat(0.0003) // 0.03%
	}
	if c.MaxMoqDeviation.IsZero() {
		// max tolerance of 5x of the minium order quantity of the market.
		c.MaxMoqDeviation = fixedpoint.NewFromInt(5)
	}
	if c.MaxQuoteDeviation.IsZero() {
		// max tolerance of position deviation in quote currency
		c.MaxQuoteDeviation = fixedpoint.NewFromFloat(500.0)
	}
}

// DepthQueryService queries an order book snapshot over REST.
type DepthQueryService interface {
	QueryDepth(ctx context.Context, symbol string) (types.SliceOrderBook, int64, error)
}

type Strategy struct {
	Environment *bbgo.Environment

	// strategy mutex
	// lock before update the strategy state, such as current round, selected market, etc
	mu sync.Mutex

	DryRun                 bool     `json:"dryRun"`
	ClosingAllOnStartup    bool     `json:"closingAllOnStartup"`
	RemoveOnStartupSymbols []string `json:"removeOnStartupSymbols"`

	// AppliedStartupRemovals records the symbols whose active rounds have already been
	// removed on a previous startup for the current RemoveOnStartupSymbols config.
	AppliedStartupRemovals map[string]struct{} `persistence:"appliedStartupRemovals"`

	InstanceTag string `json:"instanceTag"`

	// Session configuration
	SpotSession    string `json:"spotSession"`
	FuturesSession string `json:"futuresSession"`

	FuturesAccountUpdatePeriod types.Duration `json:"futuresAccountUpdatePeriod"`
	futuresAccountUpdater      *FuturesAccountUpdater

	// CandidateSymbols is the list of symbols to consider for selection
	// IMPORTANT: xfundingv2 is now assuming trading on U-major pairs
	CandidateSymbols       []string       `json:"candidateSymbols"`
	OpenPositionInterval   types.Duration `json:"openPositionInterval"`
	TransitRoundInterval   types.Duration `json:"transitRoundInterval"`
	RoundRebalanceInterval types.Duration `json:"roundRebalanceInterval"`

	// round closing conditions
	// TODO: move all the closing conditions into a separate struct
	MaxClosingLossRatio              fixedpoint.Value `json:"maxClosingLossRatio"`
	MinExitRate                      fixedpoint.Value `json:"minExitRate"`
	HardMinExitRate                  fixedpoint.Value `json:"hardMinExitRate"`
	ExitPnLRatio                     fixedpoint.Value `json:"exitPnLRatio"`
	ConsecutiveNegFundingIncomeLimit int              `json:"consecutiveNegFundingIncomeLimit"`

	// TickSymbol is the symbol used for ticking the strategy, default to the first candidate symbol
	TickSymbol   string         `json:"tickSymbol"`
	TickInterval types.Interval `json:"tickInterval"`

	FeeSymbol             string                      `json:"feeSymbol"`
	MinNotionalMultiplier fixedpoint.Value            `json:"minNotionalMultiplier"`
	FeeDiscountRate       map[string]fixedpoint.Value `json:"feeDiscountRate"`
	QuoteCurrency         string                      `json:"quoteCurrency"`

	PendingRoundGracePeriod types.Duration   `json:"pendingRoundGracePeriod"`
	MaxPendingRoundRetry    int              `json:"maxPendingRoundRetry"`
	TWAPWorkerConfig        TWAPWorkerConfig `json:"twap"`

	// followerTWAPWorkerConfig is derived from TWAPWorkerConfig (the leader config)
	// with taker orders, so the follower TWAP worker can hedge the leader's fills
	// reliably by crossing the spread. Set in Defaults.
	UseFollowerTWAPWorkerConfig bool `json:"useFollowerTWAPWorkerConfig"`
	followerTWAPWorkerConfig    TWAPWorkerConfig

	// Market selection criteria
	MarketSelectionConfig *MarketSelectionConfig      `json:"marketSelection,omitempty"`
	MaxPositionExposure   map[string]fixedpoint.Value `json:"maxPositionExposure"`
	// TradeBalanceRatio is the ratio of the asset balance to be invested on the spot market.
	TradeBalanceRatio fixedpoint.Value `json:"tradeBalanceRatio"`
	// LastTradeBalanceRatio is the ratio of the asset balance to be invested on the spot market for the last candidate symbol.
	LastTradeBalanceRatio fixedpoint.Value `json:"lastTradeBalanceRatio"`

	HaltRoundNotificationInterval types.Duration `json:"haltRoundNotificationInterval"`
	haltNotificationLimiters      map[string]*rate.Limiter

	CriticalErrorConfig CriticalErrorConfig                            `json:"criticalErrorConfig"`
	CircuitBreakers     map[string]*circuitbreaker.BasicCircuitBreaker `json:"circuitBreakers"`

	SlackAlert slackalert.SlackAlert `json:"slackAlert"`

	Leverage fixedpoint.Value `json:"leverage"`

	spotSession, futuresSession *bbgo.ExchangeSession
	futuresService              FuturesService

	// sharedWallet is true when spot and futures trade from the same wallet, so no transfer is needed
	sharedWallet bool

	// stream order books to keep track of the latest order book for the candidate symbols
	futuresOrderBooks, spotOrderBooks map[string]*types.StreamOrderBook

	updateLastPriceC                  chan time.Time
	futuresMarkPrices, spotLastPrices map[string]fixedpoint.Value

	candidateSymbols          []string
	costEstimator             *CostEstimator
	preliminaryMarketSelector *MarketSelector

	coinmarketcapClient *coinmarketcap.DataSource

	// persistence states
	// PendingRounds are the rounds that are waiting for the preparation work to be done
	// before entering the active round list, such as fee asset preparation, transfer, etc.
	PendingRounds map[string]*PendingRound `persistence:"pendingRounds"`

	// ActiveRounds are the rounds that are actively trading or holding positions.
	// rounds in the active list should be at the state of either RoundOpening, RoundReady or RoundClosing.
	ActiveRounds map[string]*ArbitrageRound `persistence:"activeRounds"`

	// closed rounds that are waiting for cleanup
	// the cleanup process is to
	// 1. ensure that the positions will restore to zero
	// 2. all open orders are canceled.
	// 3. collaterals are transferred back to the spot account.
	// NOTE: the round in the ClosedRoundTasks queue should be of state RoundClosed or RoundStopped
	MaxClosedRetryCnt int                        `json:"maxClosedRetryCnt"`
	ClosedRoundTasks  map[string]*CloseRoundTask `persistence:"closedRounds"`

	// the positions are shared across rounds and the executors of the same symbol.
	SpotPositions    map[string]*types.Position `persistence:"spotPositions"`
	FuturesPositions map[string]*types.Position `persistence:"futuresPositions"`

	// StatsPeriod controls the duration of logging the stats of the strategy, such as the number of active rounds, pending rounds, closed rounds, etc.
	StatsPeriod   types.Duration `json:"statsPeriod"`
	lastStatsTime time.Time

	// order executors for each symbol
	// we need to cache the executors as map at startup since the executors are bound to the user data stream (via `.Bind()`).
	// if we do no reuse them and create new executor at each round, the callbacks of the user data stream will be full of stale executors.
	spotGeneralOrderExecutors    map[string]*bbgo.GeneralOrderExecutor
	futuresGeneralOrderExecutors map[string]*bbgo.GeneralOrderExecutor

	logger     logrus.FieldLogger
	logLimiter *rate.Limiter

	// slackEvtID is the interactive-message dispatch key for this strategy
	// instance. It's for the interactive close round feature.
	slackEvtID     string
	SlackAuthUsers []string `json:"slackAuthUsers"`

	lastTickTime time.Time

	RebalanceInterval types.Duration `json:"rebalanceInterval"`
	lastRebalanceTime time.Time

	// roundInsertService persists closed round records into the database.
	// nil when no database is configured (e.g. backtesting).
	roundInsertService *RoundInsertService

	fundingIncomeC chan time.Time

	ctx    context.Context
	cancel context.CancelFunc
}

func (s *Strategy) ID() string {
	return ID
}

func (s *Strategy) InstanceID() string {
	return fmt.Sprintf("%s-%s-%s-futures", ID, s.InstanceTag, s.MarketSelectionConfig.FuturesDirection)
}

func (s *Strategy) Defaults() error {
	if s.FuturesAccountUpdatePeriod.Duration() == 0 {
		s.FuturesAccountUpdatePeriod = types.Duration(time.Minute * 5)
	}

	if len(s.CandidateSymbols) == 0 {
		return errors.New("empty candidateSymbols")
	}

	s.TWAPWorkerConfig.Defaults()

	if s.TickSymbol == "" {
		s.TickSymbol = s.CandidateSymbols[0]
	}
	if s.TickInterval.Duration() == 0 {
		s.TickInterval = types.Interval1m
	}
	if s.OpenPositionInterval.Duration() == 0 {
		s.OpenPositionInterval = types.Duration(time.Minute * 30)
	}
	if s.TransitRoundInterval.Duration() == 0 {
		s.TransitRoundInterval = types.Duration(time.Minute * 10)
	}
	if s.RoundRebalanceInterval.Duration() == 0 {
		// default 3x of the tick interval
		s.RoundRebalanceInterval = types.Duration(s.TickInterval.Duration() * 3)
	}
	if s.MaxClosingLossRatio.IsZero() {
		s.MaxClosingLossRatio = fixedpoint.NewFromFloat(-0.03) // -3%
	}

	if s.MarketSelectionConfig == nil {
		s.MarketSelectionConfig = &MarketSelectionConfig{}
	}
	s.MarketSelectionConfig.Defaults()

	if s.MinExitRate.IsZero() {
		// default to 4% (ref: US short-term treasury rate)
		s.MinExitRate = fixedpoint.NewFromFloat(0.04) // 4%
	}
	s.MinExitRate = fixedpoint.Min(
		s.MinExitRate,
		s.MarketSelectionConfig.MinAnnualizedRate,
	)

	if s.ExitPnLRatio.IsZero() {
		s.ExitPnLRatio = fixedpoint.NewFromFloat(0.0005) // 0.05%
	}

	if s.ConsecutiveNegFundingIncomeLimit == 0 {
		s.ConsecutiveNegFundingIncomeLimit = 3
	}

	if s.TradeBalanceRatio.IsZero() {
		s.TradeBalanceRatio = fixedpoint.NewFromFloat(0.8)
	}
	if s.LastTradeBalanceRatio.IsZero() {
		s.LastTradeBalanceRatio = fixedpoint.NewFromFloat(0.9)
	}

	if s.QuoteCurrency == "" {
		s.QuoteCurrency = "USDT"
	}

	if s.PendingRoundGracePeriod.Duration() == 0 {
		s.PendingRoundGracePeriod = types.Duration(time.Minute * 10)
	}
	if s.MaxPendingRoundRetry == 0 {
		s.MaxPendingRoundRetry = 3
	}

	if s.MaxClosedRetryCnt == 0 {
		s.MaxClosedRetryCnt = 3
	}

	if s.HaltRoundNotificationInterval.Duration() == 0 {
		s.HaltRoundNotificationInterval = types.Duration(time.Minute * 30)
	}
	s.CriticalErrorConfig.Defaults()

	if s.StatsPeriod.Duration() == 0 {
		s.StatsPeriod = types.Duration(time.Hour * 2)
	}

	if s.FeeDiscountRate == nil {
		s.FeeDiscountRate = make(map[string]fixedpoint.Value)
	}
	if _, ok := s.FeeDiscountRate["spot"]; !ok {
		s.FeeDiscountRate["spot"] = fixedpoint.NewFromFloat(0.25)
	}
	if _, ok := s.FeeDiscountRate["futures"]; !ok {
		s.FeeDiscountRate["futures"] = fixedpoint.NewFromFloat(0.10)
	}
	if s.MinNotionalMultiplier.IsZero() {
		s.MinNotionalMultiplier = fixedpoint.NewFromFloat(1.3)
	}

	if s.Leverage.IsZero() {
		s.Leverage = fixedpoint.NewFromInt(2)
	}

	if s.RebalanceInterval.Duration() == 0 {
		s.RebalanceInterval = types.Duration(time.Hour)
	}

	return nil
}

func (s *Strategy) Initialize() error {
	if os.Getenv("DEBUG_XFUNDINGV2") != "" {
		s.logger = s.newDebugLogger()
	} else {
		s.logger = logrus.WithFields(logrus.Fields{
			"strategy":    ID,
			"strategy_id": s.InstanceID(),
		})
	}

	if apiKey := os.Getenv("COINMARKETCAP_API_KEY"); apiKey == "" {
		s.logger.Warn("CoinMarketCap API key not set, top cap market filtering will be disabled")
	} else {
		s.coinmarketcapClient = coinmarketcap.New(apiKey)
	}
	s.futuresOrderBooks = make(map[string]*types.StreamOrderBook)
	s.spotOrderBooks = make(map[string]*types.StreamOrderBook)

	// Initialize executor maps
	s.spotGeneralOrderExecutors = make(map[string]*bbgo.GeneralOrderExecutor)
	s.futuresGeneralOrderExecutors = make(map[string]*bbgo.GeneralOrderExecutor)
	if !bbgo.IsBackTesting {
		s.logLimiter = rate.NewLimiter(rate.Every(time.Minute*10), 1)
	}
	if s.MaxPositionExposure == nil {
		s.MaxPositionExposure = make(map[string]fixedpoint.Value)
	}
	if s.CircuitBreakers == nil {
		s.CircuitBreakers = make(map[string]*circuitbreaker.BasicCircuitBreaker)
	}
	s.haltNotificationLimiters = make(map[string]*rate.Limiter)

	s.futuresMarkPrices = make(map[string]fixedpoint.Value)
	s.spotLastPrices = make(map[string]fixedpoint.Value)

	s.followerTWAPWorkerConfig = s.TWAPWorkerConfig
	// If follower twap enabled, the follower TWAP worker always crosses the spread with
	// taker orders so it can hedge the leader's fills reliably; the leader keeps the configured order type.
	if s.UseFollowerTWAPWorkerConfig {
		s.followerTWAPWorkerConfig.OrderType = TWAPOrderTypeTaker
	}

	return nil
}

func (s *Strategy) Validate() error {
	if len(s.CandidateSymbols) == 0 {
		return errors.New("candidateSymbols is required")
	}

	for symbol, maxExposure := range s.MaxPositionExposure {
		if maxExposure.Sign() < 0 {
			return fmt.Errorf("maxPositionExposure should be positive: %s", symbol)
		}
	}
	for feeType, rate := range s.FeeDiscountRate {
		if rate.Sign() < 0 || rate.Compare(fixedpoint.One) > 0 {
			return fmt.Errorf("feeDiscountRate[%s] should be between 0 and 1: %s", feeType, rate)
		}
	}
	if s.MaxClosingLossRatio.Sign() > 0 {
		return fmt.Errorf("maxClosingLossRatio should be negative: %s", s.MaxClosingLossRatio)
	}

	if s.InstanceTag == "" {
		return errors.New("instanceTag is required")
	}

	if s.MinExitRate.Sign() < 0 {
		return fmt.Errorf("minExitRate should be positive: %s", s.MinExitRate)
	}
	if s.HardMinExitRate.Sign() < 0 {
		return fmt.Errorf("hardMinExitRate should be positive: %s", s.HardMinExitRate)
	}
	if s.HardMinExitRate.Compare(s.MinExitRate) > 0 {
		return fmt.Errorf("expecting hardMinExitRate ≤ minExitRate, got %s and %s", s.HardMinExitRate, s.MinExitRate)
	}
	if s.MinNotionalMultiplier.Compare(fixedpoint.One) < 0 {
		return fmt.Errorf("minNotionalMultiplier should be greater than or equal to 1: %s", s.MinNotionalMultiplier)
	}

	if err := s.TWAPWorkerConfig.Validate(); err != nil {
		return fmt.Errorf("invalid TWAP worker config: %w", err)
	}

	return nil
}

func (s *Strategy) CrossSubscribe(sessions map[string]*bbgo.ExchangeSession) {
	spotSession, ok := sessions[s.SpotSession]
	if !ok {
		s.logger.Warnf("spot session %s not found, skip subscription", s.SpotSession)
		return
	}
	futuresSession, ok := sessions[s.FuturesSession]
	if !ok {
		s.logger.Warnf("futures session %s not found, skip subscription", s.SpotSession)
		return
	}
	// subscribe kline events for ticking the strategy
	spotSession.Subscribe(types.KLineChannel, s.TickSymbol, types.SubscribeOptions{Interval: s.TickInterval})
	// subscribe kline events for updating the tick price of the active rounds
	for _, symbol := range s.CandidateSymbols {
		futuresSession.Subscribe(types.KLineChannel, symbol, types.SubscribeOptions{Interval: s.TickInterval})
	}
}

func (s *Strategy) CrossRun(
	parent context.Context, _ bbgo.OrderExecutionRouter, sessions map[string]*bbgo.ExchangeSession,
) error {
	ctx, cancel := context.WithCancel(parent)
	s.ctx = ctx
	s.cancel = cancel
	// Initialize position maps (may be populated by LoadState if persisted state exists)
	if s.SpotPositions == nil {
		s.SpotPositions = make(map[string]*types.Position)
	}
	if s.FuturesPositions == nil {
		s.FuturesPositions = make(map[string]*types.Position)
	}

	// Initialize round maps (may be populated by LoadState if persisted state exists)
	if s.ActiveRounds == nil {
		s.ActiveRounds = make(map[string]*ArbitrageRound)
	}
	if s.ClosedRoundTasks == nil {
		s.ClosedRoundTasks = make(map[string]*CloseRoundTask)
	}
	s.logger.Debugf("active rounds: %d, closed rounds: %d", len(s.ActiveRounds), len(s.ClosedRoundTasks))

	// cleanup pending rounds on startup
	s.PendingRounds = make(map[string]*PendingRound)

	// remove the symbols that are configured to be removed on startup
	s.removeRoundsOnStartup()

	s.spotSession = sessions[s.SpotSession]
	s.futuresSession = sessions[s.FuturesSession]

	if s.futuresSession == nil {
		return fmt.Errorf("futures session %s not found", s.FuturesSession)
	}
	if s.spotSession == nil {
		return fmt.Errorf("spot session %s not found", s.SpotSession)
	}
	// spot and futures exchanges should be of the same exchange
	if s.spotSession.Exchange.Name() != s.futuresSession.Exchange.Name() {
		return fmt.Errorf("spot and futures sessions must be on the same exchange: spot=%s, futures=%s",
			s.spotSession.Exchange.Name(), s.futuresSession.Exchange.Name())
	}

	if futuresEx, ok := s.futuresSession.Exchange.(types.FuturesExchange); !ok {
		return fmt.Errorf("session %s does not support futures", s.futuresSession.Name)
	} else if !futuresEx.GetFuturesSettings().IsFutures {
		return fmt.Errorf("session %s is not configured for futures trading", s.futuresSession.Name)
	}

	if err := s.checkAndFixMarginMode(s.ctx); err != nil {
		return fmt.Errorf("failed to check and fix margin mode: %w", err)
	}

	// extra setup for Binance exchange
	if err := s.setupBinance(s.ctx, s.futuresSession); err != nil {
		return err
	}
	if err := s.setupBinance(s.ctx, s.spotSession); err != nil {
		return err
	}
	// extra setup for OKX exchange
	if err := s.setupOKX(ctx); err != nil {
		return err
	}
	s.logger.Infof("fee symbol: %s, fee discount rate: spot=%s futures=%s",
		s.FeeSymbol,
		s.FeeDiscountRate["spot"].Percentage(),
		s.FeeDiscountRate["futures"].Percentage())

	if futuresService, ok := s.futuresSession.Exchange.(FuturesService); !ok {
		return fmt.Errorf("futures session exchange does not support futures service: %s", s.futuresSession.ExchangeName)
	} else {
		s.futuresService = futuresService
	}

	// setup the round insert service for persisting closed round records.
	// the database service is nil when no database is configured (e.g. backtesting).
	if s.Environment != nil && s.Environment.DatabaseService != nil && s.Environment.DatabaseService.DB != nil {
		s.roundInsertService = NewRoundInsertService(s.ctx, s.Environment.DatabaseService.DB, s.InstanceID())
		s.roundInsertService.SetLogger(s.logger)
		s.roundInsertService.Start()
	} else {
		s.logger.Warn("no database service configured, closed round records will not be persisted")
	}

	if _, ok := s.spotSession.Exchange.(types.ExchangeOrderQueryService); !ok {
		return fmt.Errorf("spot session exchange does not support order query service: %s", s.spotSession.ExchangeName)
	}
	if _, ok := s.futuresSession.Exchange.(types.ExchangeOrderQueryService); !ok {
		return fmt.Errorf("futures session exchange does not support order query service: %s", s.futuresSession.ExchangeName)
	}

	// initialize cost estimator
	futuresFeeRate := types.ExchangeFee{
		MakerFeeRate: s.futuresSession.MakerFeeRate,
		TakerFeeRate: s.futuresSession.TakerFeeRate,
	}
	spotFeeRate := types.ExchangeFee{
		MakerFeeRate: s.spotSession.MakerFeeRate,
		TakerFeeRate: s.spotSession.TakerFeeRate,
	}
	if r, ok := s.FeeDiscountRate["futures"]; ok && !r.IsZero() {
		discountFactor := fixedpoint.One.Sub(r)
		futuresFeeRate.MakerFeeRate = futuresFeeRate.MakerFeeRate.Mul(discountFactor)
		futuresFeeRate.TakerFeeRate = futuresFeeRate.TakerFeeRate.Mul(discountFactor)
	}
	if r, ok := s.FeeDiscountRate["spot"]; ok && !r.IsZero() {
		discountFactor := fixedpoint.One.Sub(r)
		spotFeeRate.MakerFeeRate = spotFeeRate.MakerFeeRate.Mul(discountFactor)
		spotFeeRate.TakerFeeRate = spotFeeRate.TakerFeeRate.Mul(discountFactor)
	}
	s.costEstimator = NewCostEstimator()
	s.costEstimator.
		SetFuturesFeeRate(futuresFeeRate).
		SetSpotFeeRate(spotFeeRate)

	// static filters
	var candidateSymbols []string
	// 1. should be listed on both spot and futures
	candidateSymbols = s.filterMarketBothListed(s.CandidateSymbols)
	// 2. filter by collateral rate
	candidateSymbols = s.filterMarketCollateralRate(s.ctx, candidateSymbols)
	// 3. filter by top N market cap
	candidateSymbols = s.filterMarketByCapSize(s.ctx, candidateSymbols)
	// 4. filter by legitimate assets (the asset can be transferred as collateral)
	candidateSymbols = s.filterLegitimateAssets(s.ctx, candidateSymbols)

	if len(candidateSymbols) == 0 {
		return errors.New("no candidate symbols after filtering")
	}
	// market checking and setup the general order executors
	// NOTE: the executors should be created first before anything else to ensure the executors get updated first.
	// The twap executors rely on the state of the general order executors to determine the filled quantity.
	s.candidateSymbols = candidateSymbols
	// set leverage for all candidate symbols
	if err := s.setLeverage(s.ctx); err != nil {
		return err
	}
	setupGeneralExecutorsForSymbol := func(symbol string) error {
		spotMarket, found := s.spotSession.Market(symbol)
		if !found {
			return fmt.Errorf("market %s not found in spot session", symbol)
		}
		futuresMarket, found := s.futuresSession.Market(symbol)
		if !found {
			return fmt.Errorf("market %s not found in futures session", symbol)
		}
		// check all symbols have the same quote currency
		if spotMarket.QuoteCurrency != s.QuoteCurrency {
			return fmt.Errorf("spot market %s quote currency %s does not match strategy quote currency %s",
				symbol, spotMarket.QuoteCurrency, s.QuoteCurrency)
		}
		if futuresMarket.QuoteCurrency != s.QuoteCurrency {
			return fmt.Errorf("futures market %s quote currency %s does not match strategy quote currency %s",
				symbol, futuresMarket.QuoteCurrency, s.QuoteCurrency)
		}

		var spotPosition, futuresPosition *types.Position
		if p, found := s.SpotPositions[symbol]; found {
			spotPosition = p
		} else {
			spotPosition = types.NewPositionFromMarket(spotMarket)
			s.SpotPositions[symbol] = spotPosition
		}
		spotPosition.UseExcludeFeeFromCostMode()
		if p, found := s.FuturesPositions[symbol]; found {
			futuresPosition = p
		} else {
			futuresPosition = types.NewPositionFromMarket(futuresMarket)
			s.FuturesPositions[symbol] = futuresPosition
		}
		futuresPosition.UseExcludeFeeFromCostMode()
		if _, found := s.spotGeneralOrderExecutors[symbol]; !found {
			spotExecutor := bbgo.NewGeneralOrderExecutor(
				s.spotSession,
				symbol,
				s.ID(),
				s.InstanceID(),
				spotPosition,
			)
			spotExecutor.OrderStore().AddOrderUpdate = true
			spotExecutor.DisableNotify()
			spotExecutor.Bind()
			if openOrders, err := s.spotSession.Exchange.QueryOpenOrders(s.ctx, symbol); err != nil {
				return fmt.Errorf("failed to query open orders for spot symbol %s: %w", symbol, err)
			} else if len(openOrders) > 0 {
				spotExecutor.ActiveMakerOrders().Add(openOrders...)
			}
			s.spotGeneralOrderExecutors[symbol] = spotExecutor
		}
		if _, found := s.futuresGeneralOrderExecutors[symbol]; !found {
			futuresExecutor := bbgo.NewGeneralOrderExecutor(
				s.futuresSession,
				symbol,
				s.ID(),
				s.InstanceID(),
				futuresPosition,
			)
			if openOrders, err := s.futuresSession.Exchange.QueryOpenOrders(s.ctx, symbol); err != nil {
				return fmt.Errorf("failed to query open orders for futures symbol %s: %w", symbol, err)
			} else if len(openOrders) > 0 {
				futuresExecutor.ActiveMakerOrders().Add(openOrders...)
			}
			futuresExecutor.OrderStore().AddOrderUpdate = true
			futuresExecutor.DisableNotify()
			futuresExecutor.Bind()
			s.futuresGeneralOrderExecutors[symbol] = futuresExecutor
		}
		return nil
	}
	for _, symbol := range s.candidateSymbols {
		if err := setupGeneralExecutorsForSymbol(symbol); err != nil {
			return err
		}
	}

	if s.FeeSymbol != "" {
		feeMarket, found := s.spotSession.Market(s.FeeSymbol)
		if !found {
			return fmt.Errorf("fee market %s not found in spot session", s.FeeSymbol)
		}
		if feeMarket.QuoteCurrency != s.QuoteCurrency {
			return fmt.Errorf("fee market %s quote currency %s does not match strategy quote currency %s",
				s.FeeSymbol, feeMarket.QuoteCurrency, s.QuoteCurrency)
		}
		var spotPosition *types.Position
		if p, found := s.SpotPositions[s.FeeSymbol]; found {
			spotPosition = p
		} else {
			spotPosition = types.NewPositionFromMarket(feeMarket)
			s.SpotPositions[s.FeeSymbol] = spotPosition
		}
		if _, found := s.spotGeneralOrderExecutors[s.FeeSymbol]; !found {
			spotExecutor := bbgo.NewGeneralOrderExecutor(
				s.spotSession,
				s.FeeSymbol,
				s.ID(),
				s.InstanceID(),
				spotPosition,
			)
			spotExecutor.OrderStore().AddOrderUpdate = true
			spotExecutor.DisableNotify()
			spotExecutor.Bind()
			s.spotGeneralOrderExecutors[s.FeeSymbol] = spotExecutor
		}
	}

	s.preliminaryMarketSelector = NewMarketSelector(*s.MarketSelectionConfig, s.futuresService, s.logger)

	// initialize depth books for model selection
	// we create new stream here to save the bandwidth of the market data stream of the sessions
	futureStream := s.futuresSession.Exchange.NewStream()
	futureStream.SetPublicOnly()
	spotStream := s.spotSession.Exchange.NewStream()
	spotStream.SetPublicOnly()
	setupStreamBooksForSymbol := func(symbol string) {
		if _, found := s.futuresOrderBooks[symbol]; !found {
			futuresBook := types.NewStreamBook(symbol, s.futuresSession.ExchangeName)
			futuresBook.BindStream(futureStream)
			futureStream.Subscribe(types.BookChannel, symbol, types.SubscribeOptions{})
			s.futuresOrderBooks[symbol] = futuresBook
		}

		if _, found := s.spotOrderBooks[symbol]; !found {
			spotBook := types.NewStreamBook(symbol, s.spotSession.ExchangeName)
			spotBook.BindStream(spotStream)
			spotStream.Subscribe(types.BookChannel, symbol, types.SubscribeOptions{})
			s.spotOrderBooks[symbol] = spotBook
		}
	}
	for _, symbol := range candidateSymbols {
		setupStreamBooksForSymbol(symbol)
	}
	// subscribe fee symbol order book for trading fee estimation
	if s.FeeSymbol != "" {
		if _, found := s.spotOrderBooks[s.FeeSymbol]; !found {
			spotBook := types.NewStreamBook(s.FeeSymbol, s.spotSession.ExchangeName)
			spotBook.BindStream(spotStream)
			spotStream.Subscribe(types.BookChannel, s.FeeSymbol, types.SubscribeOptions{})
			s.spotOrderBooks[s.FeeSymbol] = spotBook
		}
	}
	// runtime init done, setup all rounds
	for _, round := range s.allRounds() {
		symbol := round.SpotSymbol()
		// setup order executors
		if _, found := s.spotGeneralOrderExecutors[symbol]; !found {
			if err := setupGeneralExecutorsForSymbol(symbol); err != nil {
				return fmt.Errorf("failed to setup order executors for pending round symbol %s: %w", symbol, err)
			}
		}
		// setup stream books for the symbols
		if _, found := s.spotOrderBooks[symbol]; !found {
			setupStreamBooksForSymbol(symbol)
		}
		if err := round.Initialize(s.ctx, s); err != nil {
			return fmt.Errorf("failed to restore round (%s): %w", round, err)
		}
		// circuit breaker setup
		if breaker, found := s.CircuitBreakers[symbol]; !found {
			s.CircuitBreakers[symbol] = s.defaultBreaker(symbol)
		} else {
			breaker.SetMetricsInfo(
				s.ID(),
				s.InstanceID(),
				symbol,
			)
		}
		round.SetSlackAlert(s.SlackAlert)
	}

	// all round state restored, run remaining open position check
	if err := s.positionMismatchCheck(); err != nil {
		return err
	}

	for _, symbol := range s.candidateSymbols {
		if breaker, found := s.CircuitBreakers[symbol]; !found {
			s.CircuitBreakers[symbol] = s.defaultBreaker(symbol)
		} else {
			breaker.SetMetricsInfo(
				s.ID(),
				s.InstanceID(),
				symbol,
			)
		}
	}

	for _, closedRound := range s.ClosedRoundTasks {
		// give the restored closed round one more chance to be processed.
		if closedRound.RetryCnt >= s.MaxClosedRetryCnt {
			closedRound.RetryCnt--
			closedRound.Notified = false
		}
	}

	// setup halt notification limiters
	for _, symbol := range s.candidateSymbols {
		s.haltNotificationLimiters[symbol] = rate.NewLimiter(
			rate.Every(s.HaltRoundNotificationInterval.Duration()),
			1,
		)
	}
	for _, round := range s.allRounds() {
		if _, found := s.haltNotificationLimiters[round.SpotSymbol()]; !found {
			s.haltNotificationLimiters[round.SpotSymbol()] = rate.NewLimiter(
				rate.Every(s.HaltRoundNotificationInterval.Duration()),
				1,
			)
		}
	}

	if err := futureStream.Connect(s.ctx); err != nil {
		return fmt.Errorf("failed to connect future stream books: %w", err)
	}
	if err := spotStream.Connect(s.ctx); err != nil {
		return fmt.Errorf("failed to connect spot stream books: %w", err)
	}

	if !bbgo.IsBackTesting {
		// simple hack to ensure the stream books are ready
		time.Sleep(10 * time.Second)
		// NOTE: must prepare the rounds after the stream books are connected
		if err := s.prepareRounds(s.ctx); err != nil {
			return err
		}

		currentTime := time.Now()
		for _, round := range s.ActiveRounds {
			if err := round.SyncFundingFeeRecords(s.ctx, currentTime); err != nil {
				return fmt.Errorf("failed to sync funding fee records for round %s: %w", round.SpotSymbol(), err)
			}
			s.logger.Debugf("funding fee records synced for round %s", round)
		}
		s.closeDelistedRounds(currentTime)
	}

	// setup metrics for positions
	for _, position := range s.SpotPositions {
		position.Strategy = s.ID()
		position.StrategyInstanceID = s.InstanceID()
	}
	for _, position := range s.FuturesPositions {
		position.Strategy = s.ID()
		position.StrategyInstanceID = s.InstanceID()
	}

	// start round funding income syncing worker
	s.runFundingIncomeWorker(s.ctx)

	// update the last prices for the first time
	if err := s.updateLastPrices(s.ctx); err != nil {
		s.logger.WithError(err).Error("failed to update last prices at startup")
	}
	// start the last price updater worker
	s.runLastPriceWorker(s.ctx)

	// start futures account updater
	s.runFuturesAccountUpdater(s.ctx)

	// setup callbacks
	s.spotSession.MarketDataStream.OnKLineClosed(types.KLineWith(s.TickSymbol, s.TickInterval, func(kline types.KLine) {
		// end time of the kline is hh:mm:ss.999 -> add 1ms to round it up
		s.tick(s.ctx, kline.EndTime.Time().Add(time.Millisecond))
	}))

	// trade update callbacks
	s.spotSession.UserDataStream.OnTradeUpdate(func(trade types.Trade) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.logger.Infof("received spot trade: %s", trade.String())

		for _, round := range s.allRounds() {
			if round.HasOrder(trade.OrderID) {
				round.HandleSpotTrade(trade, s.spotSession.GetAccount(), trade.Time.Time())
			}
		}
	})
	s.futuresSession.UserDataStream.OnTradeUpdate(func(trade types.Trade) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.logger.Infof("received futures trade: %s", trade.String())

		for _, round := range s.allRounds() {
			if round.HasOrder(trade.OrderID) {
				round.HandleFuturesTrade(trade, s.futuresSession.GetAccount(), trade.Time.Time())
			}
		}
	})

	// order update callbacks
	s.spotSession.UserDataStream.OnOrderUpdate(func(update types.Order) {
		round, found := s.ActiveRounds[update.Symbol]
		if !found {
			return
		}
		s.logger.Debugf("spot order update: %s", update)
		round.HandleSpotOrderUpdate(update)
		bbgo.Notify("📝 Round spot order update: %s", round.String(), update)
	})
	s.futuresSession.UserDataStream.OnOrderUpdate(func(update types.Order) {
		round, found := s.ActiveRounds[update.Symbol]
		if !found {
			return
		}
		s.logger.Debugf("futures order update: %s", update)
		round.HandleFuturesOrderUpdate(update)
		bbgo.Notify("📝 Round futures order update: %s", round.String(), update)
	})

	// strategy is ready for running
	if !bbgo.IsBackTesting && s.ClosingAllOnStartup {
		s.mu.Lock()
		s.logger.Info("closing all active rounds and clearing pending rounds on startup")
		// set all active rounds to closing state and clear the pending rounds
		for _, round := range s.ActiveRounds {
			if round.State() == RoundClosing {
				continue
			}
			spotPrice, futuresPrice, _ := s.getLastPrices(
				round.SpotSymbol(),
				round.FuturesSymbol(),
			)
			round.SetClosing(time.Now(), s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			bbgo.Notify("⚠️ Round is set to closing state on startup: %s",
				round.String(),
				round.NewNotification(time.Now(), spotPrice, futuresPrice),
			)
		}
		s.mu.Unlock()
		// sync the strategy state after closing all active rounds on startup
		bbgo.Sync(s.ctx, s)
	}

	bbgo.Notify("✅ Strategy %s is up and running with %d candidate symbols: %v",
		s.InstanceID(),
		len(s.candidateSymbols),
		s.candidateSymbols,
	)

	if !bbgo.IsBackTesting {
		currentTime := time.Now()
		// tick all active rounds using freshly queried order book snapshots.
		// The stream books are not connected yet at this point, so we query the
		// order book over REST to advance the round workers once at startup.
		spotDepthService, ok := s.spotSession.Exchange.(DepthQueryService)
		if !ok {
			return fmt.Errorf("spot session exchange %s does not support depth query", s.spotSession.ExchangeName)
		}
		futuresDepthService, ok := s.futuresSession.Exchange.(DepthQueryService)
		if !ok {
			return fmt.Errorf("futures session exchange %s does not support depth query", s.futuresSession.ExchangeName)
		}
		for _, round := range s.ActiveRounds {
			spotBook, _, err := spotDepthService.QueryDepth(s.ctx, round.SpotSymbol())
			if err != nil {
				s.logger.WithError(err).Warnf("failed to query spot depth for %s, skipping initial tick", round.SpotSymbol())
				continue
			}
			futuresBook, _, err := futuresDepthService.QueryDepth(s.ctx, round.FuturesSymbol())
			if err != nil {
				s.logger.WithError(err).Warnf("failed to query futures depth for %s, skipping initial tick", round.FuturesSymbol())
				continue
			}
			round.Tick(s.ctx, currentTime, &spotBook, &futuresBook)
		}
	}

	// wire the interactive "Close Round" button. It's always on when a Slack
	// interaction dispatcher is available; silently skipped otherwise.
	if dispatcher, err := interact.GetDispatcher(); err != nil {
		s.logger.Warnf("xfundingv2 interactive close round disabled: %s", err)
	} else {
		s.slackEvtID = uuid.NewString()
		setupCloseRoundInteraction(s, dispatcher)
	}

	// Register shutdown handler to persist state
	bbgo.OnShutdown(s.ctx, func(ctx context.Context, wg *sync.WaitGroup) {
		defer wg.Done()
		bbgo.Notify("⚠️ shutting down %s", s.InstanceID())
		s.cancel()
		for symbol, executor := range s.spotGeneralOrderExecutors {
			if err := executor.GracefulCancel(ctx); err != nil {
				s.logger.WithError(err).Errorf("failed to gracefully cancel spot orders: %s", symbol)
			}
		}
		for symbol, executor := range s.futuresGeneralOrderExecutors {
			if err := executor.GracefulCancel(ctx); err != nil {
				s.logger.WithError(err).Errorf("failed to gracefully cancel futures orders: %s", symbol)
			}
		}
		// persist state
		bbgo.Sync(ctx, s)
		if s.roundInsertService != nil {
			s.roundInsertService.Stop()
		}
		s.logger.Infof("state persisted for %s", s.InstanceID())
	})

	return nil
}

func (s *Strategy) allRounds() []*ArbitrageRound {
	var rounds []*ArbitrageRound
	for _, round := range s.ActiveRounds {
		rounds = append(rounds, round)
	}
	for _, pendingRound := range s.PendingRounds {
		rounds = append(rounds, pendingRound.Round)
	}
	for _, closedRound := range s.ClosedRoundTasks {
		rounds = append(rounds, closedRound.Round)
	}
	return rounds
}

func (s *Strategy) defaultBreaker(symbol string) *circuitbreaker.BasicCircuitBreaker {
	newBreaker := circuitbreaker.NewBasicCircuitBreaker(s.ID(), s.InstanceID(), symbol)
	newBreaker.MaximumConsecutiveLossTimes = 2
	newBreaker.HaltDuration = types.Duration(time.Hour * 16)
	return newBreaker
}

func (s *Strategy) tick(ctx context.Context, tickTime time.Time) {
	if !bbgo.IsBackTesting {
		profiler := timeprofile.Start()
		defer func() {
			duration := profiler.Stop()
			// tick duration
			// ideally the tick duration should not exceed the tick interval
			s.logger.Debugf("tick duration: %s", duration)
			tickDurationMetrics.With(prometheus.Labels{
				"strategy_id": s.InstanceID(),
			}).Set(duration.Seconds())
		}()
	}
	// lock the strategy to ensure all the updates to the active rounds are seen
	s.mu.Lock()
	defer s.mu.Unlock()

	// trigger the worker to sync the funding income for all active rounds
	defer func() {
		select {
		case s.fundingIncomeC <- tickTime:
			s.logger.Debugf("sent funding income sync tick time: %s", tickTime)
		default:
			s.logger.Warnf("funding income sync tick time channel is full, skip tick time: %s", tickTime)
		}
	}()

	// trigger the worker to update the last prices
	select {
	case s.updateLastPriceC <- tickTime:
		s.logger.Debugf("sent last price update tick time: %s", tickTime)
	default:
		s.logger.Warnf("last price update tick time channel is full, skip tick time: %s", tickTime)
	}

	if !s.lastTickTime.IsZero() && (s.lastTickTime.Equal(tickTime) || tickTime.Before(s.lastTickTime)) {
		return
	}
	s.lastTickTime = tickTime

	select {
	case s.futuresAccountUpdater.C <- tickTime:
	default:
		s.logger.Warnf(
			"futures account updater tick channel is full, skip tick time: %s",
			tickTime,
		)
	}

	// start processing
	// 1. process existing active rounds
	// We need to tick the active rounds first since we need to proceed the underlying workers to update the positions.
	// So that the following checks can accurately reflect the current status of the rounds.
	for _, round := range s.ActiveRounds {
		// 1.1 tick existing active rounds
		spotOrderBook := s.spotOrderBooks[round.SpotSymbol()].Copy()
		futuresOrderBook := s.futuresOrderBooks[round.FuturesSymbol()].Copy()
		oriState := round.State()
		round.Tick(ctx, tickTime, spotOrderBook, futuresOrderBook)

		// 1.2 transit active rounds
		spotPrice, futuresPrice, lastPricesOk := s.getLastPrices(
			round.SpotSymbol(),
			round.FuturesSymbol(),
		)
		posDeviation := round.CheckPositionDeviation(
			tickTime,
			s.CriticalErrorConfig.MaxMoqDeviation,
			s.CriticalErrorConfig.MaxQuoteDeviation,
			spotPrice,
			time.Minute*15,
		)
		if round.State() != RoundReady {
			// check if the round is halted or should be halted
			halted := round.IsHalted()
			roundSymbol := round.SpotSymbol()
			if !halted && posDeviation.DeviateTooLong {
				s.logger.Warnf("round %s position deviation: %+v", roundSymbol, posDeviation)
				// the round is originally not halted but the deviation is too large -> we need to halt the round
				round.Halt(tickTime)
				bbgo.Notify("💥 Round %s halted due to large hedge deviation. Might need manual intervention: spot filled %s, futures filled %s (deviation: %s@%s)",
					roundSymbol,
					posDeviation.SpotFilled, posDeviation.FuturesFilled,
					posDeviation.DeviatedQuantity,
					posDeviation.LastPrice,
					round.NewCriticalNotification(tickTime, spotPrice, futuresPrice),
				)
				continue
			} else if halted && !posDeviation.DeviateTooLong {
				// the deviation is back to normal, resume the round
				haltedAt := round.HaltedAt()
				round.Resume()
				s.logger.Infof("round %s resumed as hedge deviation back to normal: spot filled %s, futures filled %s, last price %s",
					roundSymbol,
					posDeviation.SpotFilled,
					posDeviation.FuturesFilled,
					posDeviation.LastPrice,
				)
				bbgo.Notify("✅ Round %s resumed as hedge deviation back to normal. It was halted at %s.",
					roundSymbol,
					haltedAt.Format(time.RFC3339),
					round.NewNotification(tickTime, spotPrice, futuresPrice),
				)
			}

			// round is still halted, skip the rest of the processing
			if round.IsHalted() {
				haltedAt := round.HaltedAt()
				elapsed := tickTime.Sub(haltedAt)
				limiter, found := s.haltNotificationLimiters[round.SpotSymbol()]
				spotPrice, futuresPrice, _ := s.getLastPrices(
					round.SpotSymbol(),
					round.FuturesSymbol(),
				)
				if found && limiter.AllowN(tickTime, 1) {
					// send notification for rounds that have been halted for a while.
					bbgo.Notify("💥 Round %s halted for %s (since %s). Might need manual intervention",
						roundSymbol,
						elapsed.String(),
						haltedAt.Format(time.RFC3339),
						round.NewCriticalNotification(tickTime, spotPrice, futuresPrice),
					)
				}
				continue
			}
		}

		s.transitRound(ctx, round, tickTime)

		futuresAccount := s.futuresSession.GetAccount()
		if lastPricesOk && futuresAccount != nil {
			round.RecordMetrics(futuresAccount.FuturesInfo, posDeviation, spotPrice, futuresPrice)
		} else {
			s.logger.Warnf("unable to record metrics for round %s, lastPricesOk: %v, futuresAccount: %v", round.SpotSymbol(), lastPricesOk, futuresAccount)
		}
		// all transitions are done, check if the state has changed
		currentState := round.State()
		if oriState != currentState {
			spotPrice, futuresPrice, _ := s.getLastPrices(
				round.SpotSymbol(),
				round.FuturesSymbol(),
			)
			notification := round.NewNotification(tickTime, spotPrice, futuresPrice)
			switch currentState {
			case RoundReady:
				args := []any{
					notification,
				}
				if s.slackEvtID != "" {
					args = append(args, newInteractiveCloseRound(round, s.slackEvtID, spotPrice, futuresPrice))
				}
				bbgo.Notify("🟢 Round entered ready state: "+round.SpotSymbol(), args...)
			case RoundClosing:
				bbgo.Notify("🟡 Round is closing: "+round.SpotSymbol(), notification)
			case RoundClosed:
				// no need to attach a notification here for closed round
				// since there will be other notifications for it
				bbgo.Notify("🔴 Round is closed: " + round.String())

				// enque closed active rounds
				s.logger.Infof("move round to closed queue: %s", round)
				// stop the round
				round.Stop()
				// remove from active round queue
				delete(s.ActiveRounds, round.SpotSymbol())
				// add to closed round queue for cleanup
				s.ClosedRoundTasks[round.SpotSymbol()] = &CloseRoundTask{
					Round:    round,
					RetryCnt: 0,
				}
			}
		}
	}

	// 2. process closed round tasks
	closeRoundCtx, cancelCloseRound := context.WithTimeout(ctx, 15*time.Second)
	for _, task := range s.ClosedRoundTasks {
		round := task.Round
		if task.RetryCnt >= s.MaxClosedRetryCnt {
			if !task.Notified {
				// send notification for rounds that failed to pass the cleanup process for 3 times.
				// the symbol of the round will be blocked for opening new round until the issue is resolved.
				task.Notified = true
				spotPrice, futuresPrice, _ := s.getLastPrices(
					round.SpotSymbol(),
					round.FuturesSymbol(),
				)
				bbgo.Notify("💥 Failed to handle closed round after %d retries. Manual intervention is required.",
					s.MaxClosedRetryCnt,
					round.NewCriticalNotification(tickTime, spotPrice, futuresPrice),
				)
			}
			continue
		}

		task.LastTriedTime = tickTime
		task.RetryCnt++
		spotPrice, futuresPrice, _ := s.getLastPrices(
			round.SpotSymbol(),
			round.FuturesSymbol(),
		)
		if err := s.handleClosedRound(closeRoundCtx, task, tickTime); err != nil {
			bbgo.Notify(
				"❌ Failed to handle closed round: %s",
				err.Error(),
				task.Round.NewCriticalNotification(tickTime, spotPrice, futuresPrice),
			)
		} else {
			s.closedRoundStats(task.Round, tickTime)
			bbgo.Notify("✅ Successfully handled closed round: %s", round.String(), round.NewNotification(tickTime, spotPrice, futuresPrice))
			delete(s.ClosedRoundTasks, task.Round.SpotSymbol())
		}
	}
	cancelCloseRound()

	// 3. check if new round can be opened or existing round needs to be adjusted
	s.checkOpenNewRound(ctx, tickTime)

	// 4. process pending rounds that are waiting for fee asset preparation
	s.processPendingRounds(ctx, tickTime)

	// 5. log stats
	var notifyStats bool
	period := s.StatsPeriod.Duration()
	if s.lastStatsTime.IsZero() {
		notifyStats = true
	} else {
		notifyStats = tickTime.Sub(s.lastStatsTime) >= period
	}
	if notifyStats {
		s.notifyStats(tickTime)
		s.lastStatsTime = tickTime.Truncate(period)
	}

	// 6. strategy level rebalance
	s.rebalance(tickTime)
}

func (s *Strategy) transitRound(ctx context.Context, round *ArbitrageRound, currentTime time.Time) {
	// still in the first funding interval, do not transit
	if round.NumHoldingIntervals(currentTime) < 1 {
		if round.LastUpdateTime().IsZero() {
			round.SetUpdateTime(currentTime)
		}
		return
	}
	lastUpdateTime := round.LastUpdateTime()
	if lastUpdateTime.IsZero() {
		lastUpdateTime = currentTime
		round.SetUpdateTime(currentTime)
	}

	if currentTime.Sub(lastUpdateTime) < s.TransitRoundInterval.Duration() {
		return
	}

	// update the funding rate
	timedCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	index, err := s.futuresService.QueryPremiumIndex(timedCtx, round.FuturesSymbol())
	if err != nil {
		s.logger.WithError(err).Warnf("failed to query premium index for round: %s", round.String())
		return
	}
	// update the last funding rate for the round metrics
	round.SetLastFundingRate(index.LastFundingRate)

	oriState := round.State()
	switch oriState {
	case RoundOpening, RoundReady:
		s.transitOpeningOrReadyRoundToClosing(round, index, currentTime)
	case RoundClosing:
		s.transitClosingRound(round, currentTime)
	}
	s.logger.Debugf("transit state for round %s: %s -> %s", round.SpotSymbol(), oriState, round.State())
	round.SetUpdateTime(currentTime)
}

func (s *Strategy) transitOpeningOrReadyRoundToClosing(round *ArbitrageRound, index *types.PremiumIndex, currentTime time.Time) {
	// if the current funding rate is still favorable, stay in current state, otherwise transit to closing
	lastAnnualizedFundingRate := AnnualizedRate(index.LastFundingRate, round.syncState.FundingIntervalHours)
	spotPrice, futuresPrice, pricesOk := s.getLastPrices(
		round.SpotSymbol(),
		round.FuturesSymbol(),
	)

	if !pricesOk {
		s.logger.Warnf(
			"[transitOpeningOrReadyRoundToClosing] failed to get last prices, skipping transit: %s",
			round.String(),
		)
		return
	}

	if s.ConsecutiveNegFundingIncomeLimit > 0 {
		negFundingIncomeCnt := 0
		for _, record := range round.FundingRecordsDescending(s.ConsecutiveNegFundingIncomeLimit) {
			if record.Amount.Sign() < 0 {
				negFundingIncomeCnt++
			}
		}
		if negFundingIncomeCnt == s.ConsecutiveNegFundingIncomeLimit {
			bbgo.Notify(
				"⚠️ Consecutive negative funding income detected (%d), transit state %s -> closing: %s",
				negFundingIncomeCnt, round.State(), round.String(),
				round.NewNotification(currentTime, spotPrice, futuresPrice),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			return
		}
	}

	withinMinHoldingTime := round.NumHoldingIntervals(currentTime) < round.MinHoldingIntervals()
	unrealizedPnL := round.UnrealizedPnL(spotPrice, futuresPrice)
	totalPnL := unrealizedPnL.TotalPnL()
	spotNotional := unrealizedPnL.SpotNotional()
	reachExitPnL := totalPnL.Sign() > 0 && totalPnL.Div(spotNotional).Compare(s.ExitPnLRatio) >= 0
	if round.TriggeredFundingRate().Sign()*index.LastFundingRate.Sign() <= 0 {
		// the funding rate has flipped
		rateDiffAbs := index.LastFundingRate.Sub(round.TriggeredFundingRate()).Abs()
		if rateDiffAbs.Compare(s.CriticalErrorConfig.MaxFundingRateFlip) > 0 {
			bbgo.Notify("🚨 Round funding rate flip is too large: %s -> %s (threshold %s), closing: %s",
				round.TriggeredFundingRate(),
				index.LastFundingRate,
				s.CriticalErrorConfig.MaxFundingRateFlip,
				round.String(),
				round.NewCriticalNotification(currentTime, spotPrice, futuresPrice),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			return
		}

		// the round is still within the min holding time, keep holding
		if withinMinHoldingTime {
			s.logger.Infof(
				"[transitOpeningOrReadyRound] still within min holding hours, keep holding, current funding rate %s: %s",
				index.LastFundingRate, round,
			)
			return
		}

		// the round is beyond the max holding time, transit to closing
		if currentTime.Sub(round.StartedAt()) >= s.MarketSelectionConfig.MaxHoldingDuration.Duration() {
			bbgo.Notify(
				"⚠️ Max holding hours reached, transit state %s -> closing, current funding rate %s: %s",
				round.State(), index.LastFundingRate, round.String(),
				round.NewNotification(currentTime, spotPrice, futuresPrice),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			return
		}

		// the round is already beyond the min holding time and the funding rate has flipped
		// check if the unrealized PnL is positive
		futuresPosition := round.FuturesWorker().FilledPosition()
		futuresPositionNotional := futuresPosition.Abs().Mul(futuresPrice)
		// short position -> last funding rate is negative due to the flipped rate
		// long position -> last funding rate is positive due to the flipped rate
		// the product of the flipped rate and the position is positive
		// we need to negate the product to get the next funding income, which should be negative -> expected loss
		nextFundingIncome := index.LastFundingRate.Mul(futuresPosition).Neg()
		// the unrealized PnL reaches the exit PnL ratio or the expected unrealized net PnL is below the max closing loss ratio, transit to closing
		// That is, we will close the round either when there is profit or the estimated loss is too large
		// NOTE: MaxClosingLossRatio is negative
		if reachExitPnL || totalPnL.Add(nextFundingIncome).Div(futuresPositionNotional).Compare(s.MaxClosingLossRatio) < 0 {
			s.logger.Infof(
				"[transitOpeningOrReadyRound] unrealized total PnL: %s, next funding income: %s, futures position notional: %s, max closing loss ratio: %s",
				totalPnL, nextFundingIncome, futuresPositionNotional, s.MaxClosingLossRatio,
			)
			bbgo.Notify(
				"⚠️ Unrealized total PnL too large (%s), transit state %s -> closing, current funding rate %s: %s",
				totalPnL, round.State(), index.LastFundingRate, round.String(),
				round.NewNotification(currentTime, spotPrice, futuresPrice),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			return
		}

		if withinMinHoldingTime {
			// if it's within the minimum holding time, add an interactive close round notification
			msg := fmt.Sprintf(
				"⚠️ Round funding rate flipped %s -> %s (%s)",
				round.TriggeredFundingRate().String(), index.LastFundingRate.String(), round.SpotSymbol(),
			)
			if s.slackEvtID != "" {
				spotPrice, futuresPrice, _ := s.getLastPrices(
					round.SpotSymbol(),
					round.FuturesSymbol(),
				)
				// send a interactive close round notification when funding rate flipped
				closeRoundNotification := newInteractiveCloseRound(round, s.slackEvtID, spotPrice, futuresPrice).SetText(msg)
				bbgo.Notify(closeRoundNotification)
			} else {
				bbgo.Notify(msg)
			}
		}
		// nothing critical happened when the funding rate flipped, return here
		return
	}

	if round.State() != RoundReady {
		return
	}
	// from here, the round is ready

	if lastAnnualizedFundingRate.Abs().Compare(s.MinExitRate) <= 0 && !withinMinHoldingTime {
		// check hard min exit rate
		if !s.HardMinExitRate.IsZero() && lastAnnualizedFundingRate.Abs().Compare(s.HardMinExitRate) <= 0 {
			bbgo.Notify("⚠️ Last funding rate %s(annualized %s) is below the hard min exit rate %s, transit state %s -> closing: %s",
				index.LastFundingRate, lastAnnualizedFundingRate, s.HardMinExitRate, round.State(), round.String(),
				round.NewNotification(currentTime, spotPrice, futuresPrice),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			return
		}
		// check min exit rate and total PnL
		if reachExitPnL {
			// the round is generating profit but the funding rate is below the soft min exit rate, transit to closing
			bbgo.Notify("⚠️ Last funding rate %s(annualized %s) is below the soft min exit rate %s with total PnL %s, transit state %s -> closing: %s",
				index.LastFundingRate, lastAnnualizedFundingRate, s.MinExitRate, totalPnL, round.State(), round.String(),
				round.NewNotification(currentTime, spotPrice, futuresPrice),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
			return
		} else {
			s.logger.Infof("[transitOpeningOrReadyRound] last funding rate %s(annualized %s) is below the min exit rate %s with total PnL %s, keep holding: %s",
				index.LastFundingRate, lastAnnualizedFundingRate, s.MinExitRate, totalPnL, round.String())
		}
	}

	// nothing critical happened
	if s.allowLog(currentTime) {
		s.logger.Infof(
			"[transitOpeningOrReadyRound %s] round stays %s, current funding rate %s: %s",
			currentTime.Format(time.RFC3339), round.State().String(), index.LastFundingRate.String(), round.String(),
		)
	}
}

func (s *Strategy) transitClosingRound(round *ArbitrageRound, currentTime time.Time) {
	// the round is expired and is in closing state, keep it closing until it's closed
	if s.allowLog(currentTime) {
		s.logger.Infof("[transitClosingRound %s] round is closing: %s",
			currentTime.Format(time.RFC3339), round.String())
	}
}

func (s *Strategy) checkOpenNewRound(ctx context.Context, currentTime time.Time) {
	var lastOpenTime time.Time
	for _, round := range s.ActiveRounds {
		startTime := round.StartedAt()
		if lastOpenTime.IsZero() {
			lastOpenTime = startTime
			continue
		}
		if startTime.After(lastOpenTime) {
			lastOpenTime = startTime
		}
	}
	if !lastOpenTime.IsZero() && currentTime.Sub(lastOpenTime) < s.OpenPositionInterval.Duration() {
		// still within the open position cooldown time, do not try to open new round
		return
	}

	var legitSymbols []string
	for _, symbol := range s.candidateSymbols {
		if s.canOpenRound(symbol, currentTime) {
			legitSymbols = append(legitSymbols, symbol)
		}
	}

	candidates, err := s.preliminaryMarketSelector.
		SetActiveRounds(s.ActiveRounds).
		SelectMarkets(ctx, legitSymbols)
	if err != nil {
		s.logger.WithError(err).Warn("failed to select market candidates")
		return
	}
	if len(candidates) == 0 {
		// no candidates, nothing to do
		return
	}
	s.logger.Debugf("candidates: %+v", candidates)

	selectedCandidate := s.selectMostProfitableMarket(candidates)
	if selectedCandidate == nil {
		// no profitable candidate found, nothing to do
		return
	}
	s.logger.Debugf("most profitable candidate for new round: %+v", selectedCandidate)

	// open new round if the estimated break-even holding interval is within the max holding hours
	if selectedCandidate.MinHoldingDuration <= s.MarketSelectionConfig.MaxHoldingDuration.Duration() {
		spotExecutor := s.spotGeneralOrderExecutors[selectedCandidate.Symbol]
		spotTwap, err := NewTWAPWorker(ctx, selectedCandidate.Symbol, s.spotSession, spotExecutor, s.TWAPWorkerConfig)
		spotTwap.SetLogger(s.logger)
		spotTwap.Executor().SetDryRun(s.DryRun)
		if err != nil || spotTwap == nil {
			s.logger.WithError(err).Errorf("failed to create TWAP worker for spot %s", selectedCandidate.Symbol)
			return
		}
		spotTwap.SetTargetPosition(selectedCandidate.TargetFuturesPosition.Neg())
		futuresExecutor := s.futuresGeneralOrderExecutors[selectedCandidate.Symbol]
		// during opening, futures is the follower -> use taker orders to hedge reliably
		futuresTwap, err := NewTWAPWorker(ctx, selectedCandidate.Symbol, s.futuresSession, futuresExecutor, s.followerTWAPWorkerConfig)
		futuresTwap.SetLogger(s.logger)
		futuresTwap.Executor().SetDryRun(s.DryRun)
		if err != nil || futuresTwap == nil {
			s.logger.WithError(err).Errorf("failed to create TWAP worker for futures %s", selectedCandidate.Symbol)
			return
		}
		round := NewArbitrageRound(
			selectedCandidate.PremiumIndex,
			s.spotSession.Exchange.Name(),
			s.futuresSession.Exchange.Name(),
			selectedCandidate.MinHoldingIntervals,
			selectedCandidate.FundingIntervalHours,
			s.Leverage,
			spotTwap,
			futuresTwap,
			s.futuresService,
			s.MarketSelectionConfig.FuturesDirection,
			s.RoundRebalanceInterval.Duration(),
		)
		round.SetupMetrics(s)
		round.SetLogger(s.logger)
		// provide the leader/follower configs so the round can flip roles when closing
		round.SetTWAPConfigs(s.TWAPWorkerConfig, s.followerTWAPWorkerConfig)
		round.SetSharedWallet(s.sharedWallet)
		round.SetSpotExchangeFeeRates(
			s.costEstimator.GetSpotFeeRate(),
		)
		round.SetFuturesExchangeFeeRates(
			s.costEstimator.GetFuturesFeeRate(),
		)
		round.SetSlackAlert(s.SlackAlert)
		// enqueue the new round to pending rounds for further processing
		s.PendingRounds[selectedCandidate.Symbol] = &PendingRound{
			Round: round,
		}
		bbgo.Notify("🆕 Created new pending round: %s", round.SpotSymbol())
	} else {
		s.logger.Debugf("selected candidate %s min holding duration too long: %s > %s, skipping",
			selectedCandidate.Symbol,
			selectedCandidate.MinHoldingDuration,
			s.MarketSelectionConfig.MaxHoldingDuration.Duration(),
		)
	}
}

func (s *Strategy) allowLog(currentTime time.Time) bool {
	if s.logLimiter == nil {
		return false
	}
	return s.logLimiter.AllowN(currentTime, 1)
}

// static market filters
func (s *Strategy) filterMarketByCapSize(ctx context.Context, symbols []string) []string {
	if s.coinmarketcapClient == nil {
		return symbols
	}
	topAssets, err := s.queryTopCapAssets(ctx)
	if err != nil {
		return symbols
	}
	var candidateSymbols []string
	for _, symbol := range symbols {
		market, ok := s.futuresSession.Market(symbol)
		if !ok {
			continue
		}
		if _, found := topAssets[market.BaseCurrency]; found {
			candidateSymbols = append(candidateSymbols, symbol)
		} else {
			bbgo.Notify("skipping %s as it's not in the top cap assets", symbol)
		}
	}
	return candidateSymbols
}

func (s *Strategy) filterMarketBothListed(symbols []string) []string {
	var candidateSymbols []string
	for _, symbol := range symbols {
		_, spotOk := s.spotSession.Market(symbol)
		_, futuresOk := s.futuresSession.Market(symbol)
		if spotOk && futuresOk {
			candidateSymbols = append(candidateSymbols, symbol)
		} else {
			bbgo.Notify("skipping %s as it's not listed on both spot and futures", symbol)
		}
	}
	return candidateSymbols
}

func (s *Strategy) filterMarketCollateralRate(ctx context.Context, symbols []string) []string {
	var markets []types.Market
	for _, symbol := range symbols {
		market, ok := s.futuresSession.Market(symbol)
		if !ok {
			continue
		}
		markets = append(markets, market)
	}
	var baseAssets []string
	for _, market := range markets {
		baseAssets = append(baseAssets, market.BaseCurrency)
	}
	collateralRates, err := queryPortfolioModeCollateralRates(ctx, baseAssets)
	if err != nil {
		s.logger.WithError(err).Warn("failed to query collateral rates, skipping collateral rate filter")
		return symbols
	}
	var candidateSymbols []string
	for _, market := range markets {
		rate, ok := collateralRates[market.BaseCurrency]
		if !ok {
			continue
		}
		if rate.Compare(s.MarketSelectionConfig.MinCollateralRate) >= 0 {
			candidateSymbols = append(candidateSymbols, market.Symbol)
		} else {
			bbgo.Notify("skipping %s due to low collateral rate: %s", market.Symbol, rate.String())
		}
	}
	return candidateSymbols
}

func (s *Strategy) filterLegitimateAssets(ctx context.Context, symbols []string) []string {
	binanceEx, ok := s.futuresSession.Exchange.(*binance.Exchange)
	if !ok {
		// we now only check legitimate assets for binance futures
		return symbols
	}

	exInfo, err := binanceEx.QueryFuturesExchangeInfo(ctx)
	if err != nil {
		s.logger.WithError(err).Warnf(
			"[filterLegitimateAssets] failed to query futures exchange info for %s", s.futuresSession.Name,
		)
		return symbols
	}

	assetsMap := make(map[string]struct{})
	for _, asset := range exInfo.Assets {
		assetsMap[asset.Asset] = struct{}{}
	}
	var legitimateAssets []string
	for _, candidate := range symbols {
		if s.FeeSymbol != "" && candidate == s.FeeSymbol {
			s.logger.Warnf("[filterLegitimateAssets] candidate symbol %s is the fee symbol, removing from candidate symbols", candidate)
			continue
		}
		market, ok := s.spotSession.Market(candidate)
		if !ok {
			s.logger.Infof("[filterLegitimateAssets] failed to get market for candidate %s, removing from candidate symbols", candidate)
			continue
		}
		baseAsset := market.BaseCurrency
		if _, found := assetsMap[baseAsset]; !found {
			s.logger.Warnf("[filterLegitimateAssets] candidate symbol %s is not a legitimate asset, removing from candidate symbols", candidate)
			continue
		}
		legitimateAssets = append(legitimateAssets, candidate)
	}
	return legitimateAssets
}

// selectMostProfitableMarket selects the most profitable market among the candidates based on the estimated break-even holding intervals
// it will also return the target position for the futures trade
// the most profitable market is the one with the shortest break-even holding intervals
func (s *Strategy) selectMostProfitableMarket(candidates []MarketCandidate) *MarketCandidate {
	if len(candidates) == 0 {
		return nil
	}
	spotAccount := s.spotSession.GetAccount()
	breakevenIntervals := make(map[string]fixedpoint.Value)
	targetFuturePositions := make(map[string]fixedpoint.Value)
	// totalQuoteAmount = price * targetSize * feeRateFactor, where feeRateFactor = 1 + 2*feeRate (buy and sell fee)
	// so the targetSize = totalQuoteAmount / (price * feeRateFactor)
	feeRate := s.costEstimator.GetSpotFeeRate().TakerFeeRate
	feeRateFactor := fixedpoint.One.Add(feeRate.Mul(fixedpoint.Two))
	for _, candidate := range candidates {
		spotMarket, spotOk := s.spotSession.Market(candidate.Symbol)
		futuresMarket, futuresOk := s.futuresSession.Market(candidate.Symbol)
		if !spotOk || !futuresOk {
			continue
		}
		var targetSize, minHoldingIntervals fixedpoint.Value
		var negPosition bool
		if s.MarketSelectionConfig.FuturesDirection == types.PositionShort {
			negPosition = true
			if candidate.PremiumIndex.LastFundingRate.Sign() <= 0 {
				// the funding rate is not favorable for short futures, skip
				continue
			}
			// long spot -> find the amount for the quote currency
			quoteBalance, ok := spotAccount.Balance(spotMarket.QuoteCurrency)
			if !ok {
				continue
			}
			totalQuoteAmount := s.quoteAmountForBet(quoteBalance.Available)
			if totalQuoteAmount.IsZero() {
				continue
			}
			// long spot -> trade on the sell side of the order book
			// targetSize = totalQuoteAmount / (price * feeRateFactor)
			sellBook := s.spotOrderBooks[candidate.Symbol].SideBook(types.SideTypeSell)
			spotPrice := sellBook.AverageDepthPriceByQuote(totalQuoteAmount, 0)
			targetSize = totalQuoteAmount.Div(spotPrice.Mul(feeRateFactor))
			// short futures -> trade on the buy side of the order book
			buyBook := s.futuresOrderBooks[candidate.Symbol].SideBook(types.SideTypeBuy)
			futuresPrice := buyBook.AverageDepthPrice(targetSize)
			// short futures -> target future position should be negative
			holdingIntervals, err := s.calculateMinHoldingIntervals(candidate, futuresPrice, targetSize.Neg())
			if err != nil {
				continue
			}
			minHoldingIntervals = holdingIntervals
		} else if s.MarketSelectionConfig.FuturesDirection == types.PositionLong {
			negPosition = false
			if candidate.PremiumIndex.LastFundingRate.Sign() >= 0 {
				// the funding rate is not favorable for long futures, skip
				continue
			}
			baseBalance, ok := spotAccount.Balance(spotMarket.BaseCurrency)
			if !ok {
				continue
			}
			// totalQuoteAmount = price * totalBase and targetSize = totalQuoteAmount / (price * feeRateFactor)
			// so targetSize = totalBase / feeRateFactor
			totalBase := baseBalance.Available.Mul(s.TradeBalanceRatio)
			targetSize = totalBase.Div(feeRateFactor)
			// long futures -> trade on the sell side of the order book
			sellBook := s.futuresOrderBooks[candidate.Symbol].SideBook(types.SideTypeSell)
			futuresPrice := sellBook.AverageDepthPrice(targetSize)
			// long futures -> target future position should be positive
			holdingIntervals, err := s.calculateMinHoldingIntervals(candidate, futuresPrice, totalBase)
			if err != nil {
				continue
			}
			minHoldingIntervals = holdingIntervals
		} else {
			return nil
		}
		targetSize = fixedpoint.Min(
			spotMarket.TruncateQuantity(targetSize),
			futuresMarket.TruncateQuantity(targetSize),
		)
		breakevenIntervals[candidate.Symbol] = minHoldingIntervals
		if negPosition {
			targetSize = targetSize.Neg()
		}
		targetFuturePositions[candidate.Symbol] = targetSize
	}
	if len(breakevenIntervals) == 0 {
		return nil
	}
	// shallow copy the candidates slice
	sortedCandidates := append([]MarketCandidate(nil), candidates...)
	sort.Slice(sortedCandidates, func(i, j int) bool {
		candidate1 := sortedCandidates[i]
		candidate2 := sortedCandidates[j]
		return breakevenIntervals[candidate1.Symbol].Compare(breakevenIntervals[candidate2.Symbol]) <= 0
	})
	bestCandidate := &sortedCandidates[0]
	targetPosition := targetFuturePositions[bestCandidate.Symbol]
	if targetPosition.IsZero() {
		return nil
	}

	bestMarket, ok := s.spotSession.Market(bestCandidate.Symbol)
	if !ok {
		return nil
	}
	if maxExposure, ok := s.MaxPositionExposure[bestMarket.BaseCurrency]; ok && targetPosition.Abs().Compare(maxExposure) > 0 {
		if targetPosition.Sign() > 0 {
			targetPosition = maxExposure
		} else {
			targetPosition = maxExposure.Neg()
		}
	}
	// set the estimated min holding interval for the selected candidate
	bestCandidate.MinHoldingIntervals = breakevenIntervals[bestCandidate.Symbol].Int()
	numHoldingHours := bestCandidate.MinHoldingIntervals * bestCandidate.FundingIntervalHours
	bestCandidate.MinHoldingDuration = time.Duration(numHoldingHours) * time.Hour
	bestCandidate.TargetFuturesPosition = targetPosition
	return bestCandidate
}

func (s *Strategy) quoteAmountForBet(quoteAvailable fixedpoint.Value) fixedpoint.Value {
	remainingCandidates := len(s.candidateSymbols) - len(s.ActiveRounds)
	if remainingCandidates == 1 {
		// the last symbol, use all the available quote balance for the bet
		return quoteAvailable.Mul(s.LastTradeBalanceRatio)
	}
	return quoteAvailable.Mul(s.TradeBalanceRatio)
}

func (s *Strategy) calculateMinHoldingIntervals(candidate MarketCandidate, bestPrice, targetPosition fixedpoint.Value) (fixedpoint.Value, error) {
	s.costEstimator.SetTargetPosition(targetPosition)
	spotOrderBook, spotFound := s.spotOrderBooks[candidate.Symbol]
	futuresOrderBook, futuresFound := s.futuresOrderBooks[candidate.Symbol]
	if !spotFound || !futuresFound {
		return fixedpoint.Zero, errors.New("order book not found for candidate symbol")
	}
	spotOrderBookSnapshot := spotOrderBook.Copy()
	futuresOrderBookSnapshot := futuresOrderBook.Copy()

	estimateEntryCost, err := s.costEstimator.EstimateEntryCost(true, spotOrderBookSnapshot, futuresOrderBookSnapshot)
	if err != nil {
		return fixedpoint.Zero, err
	}
	estimateExitCost, err := s.costEstimator.EstimateExitCost(true, spotOrderBookSnapshot, futuresOrderBookSnapshot)
	if err != nil {
		return fixedpoint.Zero, err
	}
	totalCost := estimateEntryCost.
		TotalFeeCost().
		Add(estimateEntryCost.SpreadPnL).
		Add(estimateExitCost.TotalFeeCost()).
		Add(estimateExitCost.SpreadPnL)
	amount := targetPosition.Abs().Mul(bestPrice)
	estimateFundingFeePerInterval := amount.Mul(candidate.PremiumIndex.LastFundingRate.Abs())
	if estimateFundingFeePerInterval.IsZero() {
		return fixedpoint.Zero, fmt.Errorf("estimated funding fee per interval is zero for candidate %s", candidate.Symbol)
	}
	breakEvenIntervals := totalCost.Div(estimateFundingFeePerInterval).Round(0, fixedpoint.Up)
	if breakEvenIntervals.Sign() <= 0 {
		breakEvenIntervals = fixedpoint.One
	}
	return breakEvenIntervals, nil
}

type CloseRoundTask struct {
	Round         *ArbitrageRound `json:"round"`
	RetryCnt      int             `json:"retry_cnt"`
	LastTriedTime time.Time       `json:"last_tried_time"`
	Notified      bool            `json:"notified"`
}

// handleClosedRound handles the cleanup of a closed round
// the returned error of this function will be considered as a critical error
func (s *Strategy) handleClosedRound(ctx context.Context, task *CloseRoundTask, tickTime time.Time) error {
	round := task.Round
	futuresOrderbook := s.futuresOrderBooks[round.FuturesSymbol()].Copy()
	futuresMidPrice := getMidPrice(futuresOrderbook)
	// if the remaining quantity is too large, return an critical error
	// the error will prevent the round being removed from closed rounds and stop creating new round on the same symbol
	remainingNotional := round.FuturesWorker().RemainingQuantity().Mul(futuresMidPrice)
	if remainingNotional.Abs().Compare(s.CriticalErrorConfig.MaxRemainingNotional) >= 0 {
		return fmt.Errorf(
			"[handleClosedRound] remaining notional %s > %s: %s",
			remainingNotional,
			s.CriticalErrorConfig.MaxRemainingNotional,
			round,
		)
	}

	// clean up open orders if there is any
	if err := round.SpotWorker().Executor().CancelOpenOrders(ctx); err != nil {
		return fmt.Errorf(
			"[handleClosedRound] failed to cancel open spot orders for %s: %w",
			round.SpotSymbol(),
			err,
		)
	}
	if err := round.FuturesWorker().Executor().CancelOpenOrders(ctx); err != nil {
		return fmt.Errorf(
			"[handleClosedRound] failed to cancel open futures orders for %s: %w",
			round.FuturesSymbol(),
			err,
		)
	}

	// close futures positions if there is any
	if err := round.Cleanup(ctx, futuresOrderbook); err != nil {
		return fmt.Errorf("[handleClosedRound] failed to close remaining positions for the futures: %w", err)
	}
	// remove the orders from the order store
	spotExecutor := s.spotGeneralOrderExecutors[round.SpotSymbol()]
	for _, order := range round.SpotWorker().Executor().AllOrders() {
		spotExecutor.OrderStore().Remove(order)
	}
	futuresExecutor := s.futuresGeneralOrderExecutors[round.FuturesSymbol()]
	for _, order := range round.FuturesWorker().Executor().AllOrders() {
		futuresExecutor.OrderStore().Remove(order)
	}

	// transfer any residual collateral back to the spot account.
	asset := round.CollateralAsset()
	if s.sharedWallet {
		// the collateral is already available on spot
		s.logger.Debugf("[handleClosedRound] shared wallet, no %s to transfer back to spot", asset)
	} else if round.TriggeredTargetPosition().Sign() > 0 {
		// short futures: the net balance of the collateral asset on the futures account should be zero
		account, err := s.futuresSession.UpdateAccount(ctx)
		if err != nil {
			return fmt.Errorf("[handleClosedRound] failed to update futures account when handling round exit: %w", err)
		}
		// get balance
		balance, ok := account.Balance(asset)
		if !ok {
			// the exchange may skip the asset with 0 balance, so we assume the balance is 0 if it's not found
			s.logger.Warnf("[handleClosedRound] balance not found for asset %s when handling round exit: %s", asset, round.String())
		} else {
			// if it's not zero, transfer the residual amount back to the spot account
			residualAmount := balance.Net()
			if balance.MaxWithdrawAmount != nil {
				residualAmount = fixedpoint.Min(residualAmount, *balance.MaxWithdrawAmount)
			}
			if residualAmount.Sign() > 0 {
				if err := s.futuresService.TransferFuturesAccountAsset(ctx, asset, residualAmount, types.TransferOut); err != nil {
					return fmt.Errorf("[handleClosedRound] failed to transfer %s %s during round exit: %w", balance.Available, asset, err)
				}
				bbgo.Notify("⬅️ Transferred %s %s back to spot account for closed round: %s",
					residualAmount,
					asset,
					round.String(),
				)
			}
		}
	} else {
		// TODO: handle closed round in long futures mode
	}

	// sync funding fee records for the round
	// get the round ready for realized PnL calculation and cleanup
	if err := round.SyncFundingFeeRecords(ctx, tickTime); err != nil {
		return fmt.Errorf("[handleClosedRound] failed to sync funding fee records for round %s: %w", round, err)
	}
	return nil
}

func (s *Strategy) closedRoundStats(round *ArbitrageRound, tickTime time.Time) {
	pnl := round.RealizedPnL()
	bbgo.Notify("Round Realized PnL %s", round.SpotSymbol(), pnl)
	if breaker, found := s.CircuitBreakers[round.SpotSymbol()]; found {
		breaker.RecordProfit(pnl.TotalPnL(), tickTime)
	} else {
		s.logger.Warnf("circuit breaker not found for symbol %s when recording profit: %s", round.SpotSymbol(), pnl)
	}

	// insert closed round records into database
	if s.roundInsertService != nil {
		select {
		case s.roundInsertService.C <- round:
			s.logger.Debugf("sent closed round to insert service: %s", round)
		default:
			s.logger.Warnf("insert service channel is full, skipping closed round insert: %s", round)
		}
	}
}

func (s *Strategy) canOpenRound(symbol string, currentTime time.Time) bool {
	// cannot open new round for the symbol if it's halted
	if breaker, found := s.CircuitBreakers[symbol]; found {
		if reason, halted := breaker.IsHalted(currentTime); halted {
			s.logger.Warnf("[canOpenRound] circuit breaker is triggered for symbol %s: %s", symbol, reason)
			return false
		}
	}

	// can only open new round for the symbol if there is none
	_, pending := s.PendingRounds[symbol]
	_, active := s.ActiveRounds[symbol]
	_, closed := s.ClosedRoundTasks[symbol]

	return !pending && !active && !closed
}

func (s *Strategy) newDebugLogger() *logrus.Entry {
	logger := logrus.New()
	logger.SetFormatter(logrus.StandardLogger().Formatter)
	logger.SetOutput(logrus.StandardLogger().Out)
	logger.SetLevel(logrus.DebugLevel)
	return logger.WithFields(logrus.Fields{
		"strategy":    ID,
		"strategy_id": s.InstanceID(),
	})
}

func (s *Strategy) notifyStats(currentTime time.Time) {
	bbgo.Notify("📊 Round stats: %d active rounds, %d pending rounds, %d closed rounds",
		len(s.ActiveRounds),
		len(s.PendingRounds),
		len(s.ClosedRoundTasks),
	)
	activeRounds := s.sortedActiveRounds()
	if len(activeRounds) > 0 {
		bbgo.Notify("Active Rounds")
		for _, round := range activeRounds {
			spotPrice, futuresPrice, ok := s.getLastPrices(
				round.SpotSymbol(),
				round.FuturesSymbol(),
			)
			if !ok {
				s.logger.Warnf(
					"failed to get last prices, skipping notification: %s",
					round.String(),
				)
				continue
			}

			// additionally emit an interactive "Close Round" message for Ready rounds
			// so an operator can close them on demand. The plain attachment above is
			// left unchanged, so the round still appears in the "Active Rounds" batch.
			if round.State() == RoundReady && s.slackEvtID != "" {
				bbgo.Notify(
					round.NewNotification(currentTime, spotPrice, futuresPrice),
					newInteractiveCloseRound(round, s.slackEvtID, spotPrice, futuresPrice),
				)
			} else {
				bbgo.Notify(round.NewNotification(currentTime, spotPrice, futuresPrice))
			}

			if s.roundInsertService != nil {
				if err := s.roundInsertService.InsertActiveRound(round, spotPrice, futuresPrice); err != nil {
					s.logger.WithError(err).Warnf("failed to insert active round to database: %s", round)
				}
			}
		}
	}

	var pendingRoundNotifications []any
	for _, pendingRound := range s.PendingRounds {
		spotPrice, futuresPrice, _ := s.getLastPrices(
			pendingRound.Round.SpotSymbol(),
			pendingRound.Round.FuturesSymbol(),
		)
		pendingRoundNotifications = append(pendingRoundNotifications, pendingRound.Round.NewNotification(currentTime, spotPrice, futuresPrice))
	}
	if len(pendingRoundNotifications) > 0 {
		bbgo.Notify("Pending Rounds", pendingRoundNotifications...)
	}

	var closedRoundNotifications []any
	for _, closedRoundTask := range s.ClosedRoundTasks {
		spotPrice, futuresPrice, _ := s.getLastPrices(
			closedRoundTask.Round.SpotSymbol(),
			closedRoundTask.Round.FuturesSymbol(),
		)
		closedRoundNotifications = append(closedRoundNotifications, closedRoundTask.Round.NewNotification(currentTime, spotPrice, futuresPrice))
	}
	if len(closedRoundNotifications) > 0 {
		bbgo.Notify("Closed Rounds", closedRoundNotifications...)
	}
}

func (s *Strategy) sortedActiveRounds() []*ArbitrageRound {
	var rounds []*ArbitrageRound
	for _, round := range s.ActiveRounds {
		rounds = append(rounds, round)
	}
	sort.Slice(rounds, func(i, j int) bool {
		return rounds[i].StartedAt().Before(rounds[j].StartedAt())
	})
	return rounds
}

func (s *Strategy) runFundingIncomeWorker(ctx context.Context) {
	if s.fundingIncomeC != nil {
		return
	}

	s.fundingIncomeC = make(chan time.Time, 10)
	s.logger.Info("starting funding income sync worker")
	go func() {
		defer s.logger.Info("funding income sync worker exited")

		for {
			select {
			case <-ctx.Done():
				return
			case tickTime, ok := <-s.fundingIncomeC:
				if !ok {
					return
				}
				s.mu.Lock()
				for _, round := range s.ActiveRounds {
					if err := round.SyncFundingFeeRecords(ctx, tickTime); err != nil {
						s.logger.WithError(err).Warnf(
							"failed to sync funding fee records for round at %s: %s",
							tickTime.Format(time.RFC3339), round,
						)
					}
				}
				s.mu.Unlock()
			}
		}
	}()
}

// Fee rate and BNB discount.
// See: https://www.binance.com/en/fee/futureFee
func (s *Strategy) setupBinance(ctx context.Context, session *bbgo.ExchangeSession) error {
	binanceEx, ok := session.Exchange.(*binance.Exchange)
	if !ok {
		s.logger.Infof("[setupBinance] session %s is not a binance exchange, skipping", session.Name)
		return nil
	}

	enabled, err := binanceEx.QueryBnbBurnStatus(ctx)
	if err != nil {
		return fmt.Errorf("[setupBinance] failed to query BNB burn status for %s: %w", session.Name, err)
	}
	if enabled {
		s.logger.Infof("[setupBinance] BNB burn is enabled for %s", session.Name)
		if s.FeeSymbol == "" {
			s.logger.Infof("[setupBinance] overriding fee symbol to %s", s.FeeSymbol)
			s.FeeSymbol = "BNB" + s.QuoteCurrency
		}
		accountType := "spot"
		if binanceEx.IsFutures {
			accountType = "futures"
		}
		if _, found := s.FeeDiscountRate[accountType]; !found {
			var defaultRate fixedpoint.Value
			switch accountType {
			case "spot":
				defaultRate = fixedpoint.NewFromFloat(0.25)
			case "futures":
				defaultRate = fixedpoint.NewFromFloat(0.1)
			}
			s.logger.Infof("[setupBinance] overriding %s fee discount rate to %s", accountType, defaultRate.Percentage())
			s.FeeDiscountRate[accountType] = defaultRate
		}
	}
	return nil
}

// setupOKX does the setup that is specific to OKX.
//
// Spot and swap trade from the same trading account on OKX, so the wallet is shared and the strategy skips the
// transfers between spot and futures. The strategy is expected to run on a dedicated sub-account: all the balances
// of the account are considered to belong to the strategy.
func (s *Strategy) setupOKX(ctx context.Context) error {
	spotEx, spotOk := s.spotSession.Exchange.(*okex.Exchange)
	futuresEx, futuresOk := s.futuresSession.Exchange.(*okex.Exchange)
	if !spotOk || !futuresOk {
		s.logger.Infof("[setupOKX] sessions %s and %s are not okex exchanges, skipping", s.spotSession.Name, s.futuresSession.Name)
		return nil
	}

	spotConfig, err := spotEx.QueryAccountConfig(ctx)
	if err != nil {
		return fmt.Errorf("[setupOKX] failed to query account config for %s: %w", s.spotSession.Name, err)
	}
	futuresConfig, err := futuresEx.QueryAccountConfig(ctx)
	if err != nil {
		return fmt.Errorf("[setupOKX] failed to query account config for %s: %w", s.futuresSession.Name, err)
	}
	if err := checkOKXAccounts(spotConfig, futuresConfig); err != nil {
		return fmt.Errorf("[setupOKX] %w", err)
	}

	s.sharedWallet = true
	s.logger.Infof("[setupOKX] spot and futures share the wallet of account %s", spotConfig.Uid)
	return nil
}

// checkOKXAccounts checks that the spot and futures sessions share one wallet that can be used as the margin.
func checkOKXAccounts(spot, futures *okexapi.AccountConfig) error {
	if spot.Uid != futures.Uid {
		return fmt.Errorf("spot and futures sessions must use the same okex account: spot uid=%s, futures uid=%s",
			spot.Uid, futures.Uid)
	}
	// the margin is only calculated on the whole account in multi-currency margin (3) and portfolio margin (4),
	// which is required to use the spot asset as the collateral of the swap position.
	if futures.AccountLevel < 3 {
		return fmt.Errorf("okex account must be in multi-currency margin or portfolio margin mode (acctLv >= 3), got acctLv=%d",
			int64(futures.AccountLevel))
	}
	return nil
}

func (s *Strategy) checkAndFixMarginMode(ctx context.Context) error {
	binanceFutures, ok := s.futuresSession.Exchange.(*binance.Exchange)
	if !ok {
		s.logger.Infof("[checkAndFixMarginMode] futures session %s is not a binance exchange, skipping", s.futuresSession.Name)
		return nil
	}
	futuresClient := binanceFutures.GetFuturesClient()
	req := futuresClient.NewFuturesGetMultiAssetsModeRequest()
	resp, err := req.Do(ctx)
	if err != nil {
		return err
	}

	if resp.MultiAssetsMargin {
		return nil
	}

	fixReq := futuresClient.NewFuturesChangeMultiAssetsModeRequest()
	fixReq.MultiAssetsMargin(binanceapi.MultiAssetsMarginModeOn)
	fixResp, err := fixReq.Do(ctx)
	if err != nil {
		return err
	}

	s.logger.Infof("changeMultiAssetsMode response: %+v", fixResp)
	return nil
}

// prepare active rounds
func (s *Strategy) prepareRounds(ctx context.Context) error {
	for symbol, round := range s.ActiveRounds {
		err := round.Prepare(ctx, s.spotSession, s.futuresSession)
		if err != nil {
			return fmt.Errorf("fail to prepare round %s: %w", symbol, err)
		}
	}
	return nil
}

func (s *Strategy) setLeverage(ctx context.Context) error {
	for _, symbol := range s.candidateSymbols {
		if err := s.futuresService.SetLeverage(ctx, symbol, s.Leverage.Int()); err != nil {
			return fmt.Errorf("failed to set leverage for symbol %s: %w", symbol, err)
		}
	}
	return nil
}

func (s *Strategy) getLastPrices(spotSymbol, futuresSybol string) (spotPrice, futuresPrice fixedpoint.Value, ok bool) {
	spotPrice, spotOk := s.spotLastPrices[spotSymbol]
	futuresPrice, futuresOk := s.futuresMarkPrices[futuresSybol]

	return spotPrice, futuresPrice, spotOk && futuresOk
}

func (s *Strategy) runLastPriceWorker(ctx context.Context) {
	if s.updateLastPriceC != nil {
		return
	}

	s.updateLastPriceC = make(chan time.Time, 5)
	s.logger.Info("starting last price worker")
	s.updateLastPrices(ctx)
	go func() {
		defer s.logger.Info("last price worker exited")
		for {
			select {
			case <-ctx.Done():
				return
			case tickTime, ok := <-s.updateLastPriceC:
				if !ok {
					return
				}
				if err := s.updateLastPrices(ctx); err != nil {
					s.logger.WithError(err).Errorf("failed to update last price at %s", tickTime.Format(time.RFC3339))
				}
			}
		}
	}()
}

func (s *Strategy) updateLastPrices(ctx context.Context) error {
	timedCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()

	updatedSymbols := make(map[string]struct{})
	for _, symbol := range s.candidateSymbols {
		if err := s.updateLastPricesForSymbol(timedCtx, symbol); err != nil {
			s.logger.WithError(err).Warnf("failed to update last prices for %s", symbol)
		}
		updatedSymbols[symbol] = struct{}{}
	}

	for _, round := range s.allRounds() {
		symbol := round.SpotSymbol()
		if _, found := updatedSymbols[symbol]; !found {
			if err := s.updateLastPricesForSymbol(timedCtx, symbol); err != nil {
				s.logger.WithError(err).Warnf("failed to update last prices for %s", symbol)
			}
		}
	}
	return nil
}

func (s *Strategy) updateLastPricesForSymbol(ctx context.Context, symbol string) error {
	// update spot price
	if ticker, err := s.spotSession.Exchange.QueryTicker(ctx, symbol); err != nil {
		return err
	} else {
		s.spotLastPrices[symbol] = ticker.Last
	}

	// update futures price
	if index, err := s.futuresService.QueryPremiumIndex(ctx, symbol); err != nil {
		return err
	} else {
		s.futuresMarkPrices[symbol] = index.MarkPrice
	}
	return nil
}

func (s *Strategy) closeDelistedRounds(currentTime time.Time) {
	listedCandidates := make(map[string]struct{})
	for _, symbol := range s.CandidateSymbols {
		listedCandidates[symbol] = struct{}{}
	}

	for _, round := range s.allRounds() {
		state := round.State()
		if state == RoundClosed || state == RoundStopped {
			continue
		}
		symbol := round.SpotSymbol()
		_, futuresPrice, _ := s.getLastPrices(round.SpotSymbol(), round.FuturesSymbol())
		if _, found := listedCandidates[symbol]; !found {
			s.logger.Warnf(
				"delisted round detected, closing it: %s",
				round.String(),
			)
			round.SetClosing(currentTime, s.TWAPWorkerConfig.ClosingDuration, futuresPrice)
		}
	}

}

func (s *Strategy) removeRoundsOnStartup() {
	if bbgo.IsBackTesting {
		return
	}
	if s.AppliedStartupRemovals == nil {
		s.AppliedStartupRemovals = make(map[string]struct{})
	}

	configured := make(map[string]struct{}, len(s.RemoveOnStartupSymbols))
	for _, symbol := range s.RemoveOnStartupSymbols {
		configured[symbol] = struct{}{}
	}

	// prune symbols that are no longer configured so that re-adding them later triggers
	// the removal again. This is what removes the need for the two-step reset: to remove a
	// round again (same or different symbol) the operator just edits RemoveOnStartupSymbols.
	for symbol := range s.AppliedStartupRemovals {
		if _, ok := configured[symbol]; !ok {
			s.logger.Infof("resetting round removal for symbol %s", symbol)
			delete(s.AppliedStartupRemovals, symbol)
		}
	}

	for _, symbol := range s.RemoveOnStartupSymbols {
		// already removed on a previous startup with the same config; skip so we don't
		// delete a round that was legitimately re-opened on the same symbol after removal.
		if _, done := s.AppliedStartupRemovals[symbol]; done {
			continue
		}
		// mark as handled regardless of whether an active round currently exists, so that
		// a round opened later on the same symbol is not deleted on the next restart.
		s.AppliedStartupRemovals[symbol] = struct{}{}

		round, found := s.ActiveRounds[symbol]
		if !found {
			s.logger.Warnf("no active round found for symbol %s to remove on startup", symbol)
			continue
		}
		s.logger.Warnf(
			"removing active round on startup for symbol %s: %s",
			symbol, round.String(),
		)
		delete(s.ActiveRounds, symbol)
		delete(s.SpotPositions, round.SpotSymbol())
		delete(s.FuturesPositions, round.FuturesSymbol())
	}

	// synchronize the strategy state after removing rounds on startup
	bbgo.Sync(s.ctx, s)
}

func (s *Strategy) rebalance(currentTime time.Time) {
	if bbgo.IsBackTesting {
		// no need for rebalancing when backtesting
		return
	}

	if !s.lastRebalanceTime.IsZero() && currentTime.Sub(s.lastRebalanceTime) < s.RebalanceInterval.Duration() {
		return
	}
	s.lastRebalanceTime = currentTime

	if s.MarketSelectionConfig.FuturesDirection == types.PositionShort {
		// short futures
		futuresBalances := s.futuresSession.GetAccount().Balances()

		if !s.sharedWallet && len(s.ActiveRounds) == 0 {
			// 1. check if there is quote asset on futures account when there are no active rounds
			// transfer them back to the spot account if any
			quoteBalance := futuresBalances[s.QuoteCurrency]
			if quoteBalance.Available.Sign() > 0 {
				s.logger.Infof("detected positive quote currency on futures account: %s", quoteBalance.Available.String())
				if err := s.futuresService.TransferFuturesAccountAsset(s.ctx, s.QuoteCurrency, quoteBalance.Available, types.TransferOut); err != nil {
					s.logger.WithError(err).Warnf("failed to transfer quote currency to the spot account: %s", quoteBalance.Available.String())
				} else {
					s.logger.Infof("transferred %s %s from futures account to spot account", quoteBalance.Available.String(), s.QuoteCurrency)
				}
			}
		}

		for _, symbol := range s.candidateSymbols {
			// skip active round
			if _, found := s.ActiveRounds[symbol]; found {
				continue
			}
			// the symbol has no active round, check for the base assets on spot and futures accounts

			// 2. check if there is base asset left on the futures account
			// if there is base asset left on the futures account, transfer it back to the spot account
			futuresMarket, ok := s.futuresSession.Market(symbol)
			if !ok {
				continue
			}
			baseBalanceFutures := futuresBalances[futuresMarket.BaseCurrency]
			transferred := false
			if !s.sharedWallet && baseBalanceFutures.Available.Sign() > 0 {
				s.logger.Infof("detected positive base currency on futures account: %s %s", baseBalanceFutures.Available.String(), futuresMarket.BaseCurrency)
				if err := s.futuresService.TransferFuturesAccountAsset(s.ctx, futuresMarket.BaseCurrency, baseBalanceFutures.Available, types.TransferOut); err != nil {
					s.logger.WithError(err).Warnf("failed to transfer base currency to the spot account for symbol %s: %s", symbol, baseBalanceFutures.Available.String())
				} else {
					transferred = true
					s.logger.Infof("transferred %s %s from futures account to spot account", baseBalanceFutures.Available.String(), futuresMarket.BaseCurrency)
				}
			}
			if transferred {
				// simple hack: sleep 5 seconds to wait for the balance update
				time.Sleep(5 * time.Second)
			}
			// 3. check if there is base asset on the spot account
			// if it's not dust, sell it by market order
			spotMarket, _ := s.spotSession.Market(symbol)
			spotPrice := s.spotLastPrices[symbol]
			spotBalances := s.spotSession.GetAccount().Balances()
			baseBalanceSpot := spotBalances[spotMarket.BaseCurrency]
			if baseBalanceSpot.Available.Sign() > 0 && !spotMarket.IsDustQuantity(baseBalanceSpot.Available, spotPrice) {
				s.logger.Infof("non-dust base asset detected on the spot account: %s %s", baseBalanceSpot.Available.String(), spotMarket.BaseCurrency)
				// check if there is open order for this symbol
				executor := s.spotGeneralOrderExecutors[symbol]
				openOrderBook := executor.ActiveMakerOrders()
				if openOrderBook.NumOfOrders() > 0 {
					continue
				}
				if s.spotSession.Connectivity != nil && !s.spotSession.Connectivity.IsConnected() {
					s.logger.Warnf("spot session is disconnected, skip rebalance sell for %s", symbol)
					continue
				}
				orderForm := types.SubmitOrder{
					Symbol:   symbol,
					Market:   spotMarket,
					Side:     types.SideTypeSell,
					Type:     types.OrderTypeMarket,
					Quantity: baseBalanceSpot.Available,
				}
				// place a market sell order for the base asset
				createdOrders, err := executor.SubmitOrders(
					s.ctx,
					orderForm,
				)
				if err != nil || len(createdOrders) == 0 {
					s.logger.WithError(err).Warnf("failed to submit market sell order: %v", orderForm)
				} else {
					s.logger.Infof("rebalancing market sell order submitted: %v", createdOrders[0].AsQuery())
				}
			}
		}
	}
}

func (s *Strategy) positionMismatchCheck() error {
	risks, err := s.futuresService.QueryPositionRisk(s.ctx)
	if err != nil {
		return fmt.Errorf("failed to query position risk from futures session exchange: %w", err)
	}
	risksMap := make(map[string]types.PositionRisk)
	for _, risk := range risks {
		risksMap[risk.Symbol] = risk
	}
	// if there is any open position, it should have a corresponding active round which is loaded via LoadState.
	// Otherwise, it is a mismatch and should raise an error to stop the strategy from running.
	var mismatchSymbols []string
	for _, risk := range risks {
		_, found := s.ActiveRounds[risk.Symbol]
		if !risk.PositionAmount.IsZero() && !found {
			mismatchSymbols = append(mismatchSymbols, risk.Symbol)
		}
	}
	// on the other hand, if there is active round which is not closed without a corresponding open position, it is also a mismatch.
	for symbol, round := range s.ActiveRounds {
		if round.State() == RoundClosed || round.State() == RoundStopped {
			continue
		}
		_, found := risksMap[symbol]
		if !found {
			mismatchSymbols = append(mismatchSymbols, symbol)
		}
	}

	if len(mismatchSymbols) > 0 {
		return fmt.Errorf("found position mismatch symbols %v on %s", mismatchSymbols, s.futuresSession.Exchange.Name())
	}
	return nil
}
