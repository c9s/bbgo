package xmaker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jedib0t/go-pretty/v6/table"
	"github.com/pkg/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/bbgo/sessionworker"
	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/dynamic"
	"github.com/c9s/bbgo/pkg/exchange/okex"
	"github.com/c9s/bbgo/pkg/exchange/sandbox"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	indicatorv2 "github.com/c9s/bbgo/pkg/indicator/v2"
	"github.com/c9s/bbgo/pkg/pricesolver"
	"github.com/c9s/bbgo/pkg/profile/timeprofile"
	"github.com/c9s/bbgo/pkg/report"
	"github.com/c9s/bbgo/pkg/risk/circuitbreaker"
	"github.com/c9s/bbgo/pkg/strategy/common"
	"github.com/c9s/bbgo/pkg/strategy/xmaker/pricer"
	"github.com/c9s/bbgo/pkg/strategy/xmaker/signal"
	"github.com/c9s/bbgo/pkg/style"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/util"
	"github.com/c9s/bbgo/pkg/util/timejitter"
	"github.com/c9s/bbgo/pkg/util/tradingutil"
)

var defaultMargin = fixedpoint.NewFromFloat(0.003)
var two = fixedpoint.NewFromInt(2)

const feeTokenQuoteCurrency = "USDT"

const priceUpdateTimeout = 120 * time.Second

const ID = "xmaker"

var log = logrus.WithField("strategy", ID)

var raiseWarningLevelLimiter = rate.NewLimiter(rate.Every(3*time.Second), 1)

// instanceRegistryMu and instanceRegistry enforce that only one xmaker
// instance runs per Symbol within this process. See registerInstance.
var (
	instanceRegistryMu sync.Mutex
	instanceRegistry   = make(map[string]*Strategy)
)

// registerInstance claims the given Symbol for s, returning an error if
// another instance already claimed it. Re-registering the same instance
// (same pointer) is a no-op so that Validate can be called more than once
// on the same Strategy without false-positives.
func registerInstance(s *Strategy) error {
	instanceRegistryMu.Lock()
	defer instanceRegistryMu.Unlock()

	if existing, ok := instanceRegistry[s.Symbol]; ok && existing != s {
		return fmt.Errorf("another xmaker instance is already running for symbol %s (only one xmaker instance per symbol is allowed)", s.Symbol)
	}

	instanceRegistry[s.Symbol] = s
	return nil
}

func nopCover(v fixedpoint.Value) {}

type cancelOrdersBySymbolSide interface {
	CancelOrdersBySymbolSide(
		ctx context.Context, symbol string, side types.SideType,
	) ([]types.Order, error)
}

type MutexFloat64 struct {
	value float64
	mu    sync.Mutex
}

func (m *MutexFloat64) Set(v float64) {
	m.mu.Lock()
	m.value = v
	m.mu.Unlock()
}

func (m *MutexFloat64) Get() float64 {
	m.mu.Lock()
	v := m.value
	m.mu.Unlock()
	return v
}

// Quote stores the source prices and margins for quoting
// for both bid and ask sides
type Quote struct {
	BestBidPrice, BestAskPrice fixedpoint.Value

	BidMargin, AskMargin fixedpoint.Value

	// BidLayerPips is the price pips between each layer
	BidLayerPips, AskLayerPips fixedpoint.Value
}

type SessionBinder interface {
	Bind(ctx context.Context, session *bbgo.ExchangeSession, symbol string) error
}

func init() {
	bbgo.RegisterStrategy(ID, &Strategy{})
}

type SignalMargin struct {
	Enabled   bool            `json:"enabled"`
	Scale     *bbgo.SlideRule `json:"scale,omitempty"`
	Threshold float64         `json:"threshold,omitempty"`
}

type AggregatedSignalConfig struct {
	SmoothingWindow int                       `json:"smoothingWindow"`
	SmoothingType   indicatorv2.SmoothingType `json:"smoothingType"`
}

// StrategyConfig contains all user-configurable json fields for the xmaker
// strategy. It is embedded anonymously into Strategy so these settings are
// promoted and remain accessible as s.<Field>.
type StrategyConfig struct {
	// DryRun, when true, runs the strategy against live market data but never
	// submits or cancels real orders on any exchange; intended orders and cancels
	// are only logged with a [dryRun] prefix.
	DryRun bool `json:"dryRun"`

	// MakerExchange session name
	MakerExchange string `json:"makerExchange"`
	MakerSession  string `json:"makerSession"`

	// SourceSymbol allows subscribing to a different symbol for price/book
	SourceSymbol string `json:"sourceSymbol,omitempty"`

	// SourceExchange session name
	// deprecated, use HedgeSession instead
	SourceExchange string `json:"sourceExchange"`
	HedgeSession   string `json:"hedgeSession"`

	UpdateInterval      types.Duration `json:"updateInterval"`
	HedgeInterval       types.Duration `json:"hedgeInterval"`
	OrderCancelWaitTime types.Duration `json:"orderCancelWaitTime"`

	// AdaptiveQuoteInterval adjusts the quote (place/cancel) interval based on
	// market volatility (realized volatility from trade returns). When disabled,
	// the fixed UpdateInterval is used.
	AdaptiveQuoteInterval *AdaptiveQuoteInterval `json:"adaptiveQuoteInterval,omitempty"`

	// SourceBookUpdateMonitor tracks the source order book's update frequency
	// and reconnects its stream (resyncing the book) when it drops too low.
	SourceBookUpdateMonitor *types.StreamBookMonitor `json:"sourceBookUpdateMonitor,omitempty"`

	EnableSignalMargin bool `json:"enableSignalMargin"`

	// Direction-divergence (D2) control — optional risk widener driven by signal direction conflicts
	EnableDirectionDivergence bool    `json:"enableDirectionDivergence"`
	DivergenceTau             float64 `json:"divergenceTau,omitempty"`     // magnitude threshold to ignore weak signals (τ)
	DivergenceEpsM            float64 `json:"divergenceEpsM,omitempty"`    // "no-consensus" threshold on |m|
	DivergenceMarginK         float64 `json:"divergenceMarginK,omitempty"` // k used to widen margins: margin *= (1 + k*D2)
	// Divergence-driven size and side controls
	DivergenceSizeK            float64 `json:"divergenceSizeK,omitempty"`            // sizeScale = max(0, 1 - k*D2)
	DivergenceDisableThreshold float64 `json:"divergenceDisableThreshold,omitempty"` // if D2 >= threshold, disable reverse side

	SignalSource string `json:"signalSource,omitempty"`

	SignalConfigList *signal.DynamicConfig `json:"signals"`

	SignalReverseSideMargin       *SignalMargin `json:"signalReverseSideMargin,omitempty"`
	SignalTrendSideMarginDiscount *SignalMargin `json:"signalTrendSideMarginDiscount,omitempty"`

	AggregatedSignal *AggregatedSignalConfig `json:"aggregatedSignal,omitempty"`

	// Margin is the default margin for the quote
	Margin    fixedpoint.Value `json:"margin"`
	BidMargin fixedpoint.Value `json:"bidMargin"`
	AskMargin fixedpoint.Value `json:"askMargin"`

	// MinMargin is the minimum margin protection for signal margin
	MinMargin *fixedpoint.Value `json:"minMargin"`

	// TODO: move SourceDepthLevel to HedgeMarket
	SourceDepthLevel types.Depth `json:"sourceDepthLevel"`
	MakerOnly        bool        `json:"makerOnly"`

	// MaxHedgeDelayDuration is the maximum delay duration to hedge the position
	MaxDelayHedgeDuration     types.Duration `json:"maxHedgeDelayDuration"`
	DelayHedgeSignalThreshold float64        `json:"delayHedgeSignalThreshold"`

	DelayedHedge *DelayedHedge `json:"delayedHedge,omitempty"`

	SplitHedge *SplitHedge `json:"splitHedge,omitempty"`

	SpreadMaker *SpreadMaker `json:"spreadMaker,omitempty"`

	FastCancel *FastCancel `json:"fastCancel,omitempty"`

	EnableBollBandMargin bool             `json:"enableBollBandMargin"`
	BollBandInterval     types.Interval   `json:"bollBandInterval"`
	BollBandMargin       fixedpoint.Value `json:"bollBandMargin"`
	BollBandMarginFactor fixedpoint.Value `json:"bollBandMarginFactor"`

	// MinMarginLevel is the minimum margin level to trigger the hedge
	MinMarginLevel fixedpoint.Value `json:"minMarginLevel"`

	StopHedgeQuoteBalance fixedpoint.Value `json:"stopHedgeQuoteBalance"`
	StopHedgeBaseBalance  fixedpoint.Value `json:"stopHedgeBaseBalance"`

	// UseQuoteQuantity enables the quantity calculation base on quote amount.
	// When enabled, the following fields will be interpreted as quote currency instead of base currency:
	//  - DepthQuantity
	//  - Quantity
	//  - QuantityScale: the settings will be interpreted as quote currency
	UseQuoteQuantity bool `json:"useQuoteQuantity"`

	// UseDepthPrice enables the price calculation based on depth instead of best price.
	UseDepthPrice bool `json:"useDepthPrice"`
	// DepthQuantity is the depth quantity to calculate the price based on depth.
	DepthQuantity fixedpoint.Value `json:"depthQuantity"`

	// Quantity is used for fixed quantity of the first layer
	Quantity fixedpoint.Value `json:"quantity"`

	// QuantityMultiplier is the factor that multiplies the quantity of the previous layer
	QuantityMultiplier fixedpoint.Value `json:"quantityMultiplier"`

	// QuantityScale helps user to define the quantity by layer scale
	QuantityScale *bbgo.LayerScale `json:"quantityScale,omitempty"`

	// MaxExposurePosition defines the unhedged quantity of stop
	MaxExposurePosition fixedpoint.Value `json:"maxExposurePosition"`

	MaxHedgeAccountLeverage       fixedpoint.Value `json:"maxHedgeAccountLeverage"`
	MaxHedgeQuoteQuantityPerOrder fixedpoint.Value `json:"maxHedgeQuoteQuantityPerOrder"`

	DisableHedge bool `json:"disableHedge"`

	NotifyTrade                        bool             `json:"notifyTrade"`
	NotifyIgnoreSmallAmountProfitTrade fixedpoint.Value `json:"notifyIgnoreSmallAmountProfitTrade"`

	EnableArbitrage bool `json:"enableArbitrage"`

	// RecoverTrade tries to find the missing trades via the REStful API
	RecoverTrade bool `json:"recoverTrade"`

	RecoverTradeScanPeriod types.Duration `json:"recoverTradeScanPeriod"`

	MaxQuoteQuotaRatio fixedpoint.Value `json:"maxQuoteQuotaRatio,omitempty"`

	NumLayers int `json:"numLayers"`

	// Pips is the pips of the layer prices
	Pips fixedpoint.Value `json:"pips"`

	UseSandbox              bool                        `json:"useSandbox,omitempty"`
	SandboxExchangeBalances map[string]fixedpoint.Value `json:"sandboxExchangeBalances,omitempty"`

	SyntheticHedge *SyntheticHedge `json:"syntheticHedge,omitempty"`

	AuthTimeout types.Duration `json:"authTimeout,omitempty"`

	CircuitBreaker *circuitbreaker.BasicCircuitBreaker `json:"circuitBreaker"`

	NoBorrowableCooldown types.Duration `json:"noBorrowableCooldown,omitempty"`

	ConnectionDelay types.Duration `json:"connectionDelay,omitempty"`

	ProfitReport *ProfitReportConfig `json:"profitReport,omitempty"`
}

type Strategy struct {
	common.StrategyProfitFixer

	StrategyConfig

	Environment *bbgo.Environment

	// Symbol is the maker Symbol
	Symbol      string `json:"symbol"`
	MakerSymbol string `json:"makerSymbol"`

	// --------------------------------
	// private field

	makerSession, hedgeSession *bbgo.ExchangeSession

	makerMarket, hedgeMarket types.Market

	state *State

	priceSolver *pricesolver.SimplePriceSolver

	// persistence fields
	Position    *types.Position `json:"position,omitempty" persistence:"position"`
	ProfitStats *ProfitStats    `json:"profitStats,omitempty" persistence:"profit_stats"`

	// InitialFund is the quote balance of the first run, for the equity curve
	InitialFund *report.InitialFund `json:"initialFund,omitempty" persistence:"initial_fund"`

	tradingCtx    context.Context
	cancelTrading context.CancelFunc

	positionExposure *bbgo.PositionExposure

	sourceBook, makerBook *types.StreamOrderBook
	depthSourceBook       *types.DepthBook

	activeMakerOrders *bbgo.ActiveOrderBook

	orderTimingTracker *types.OrderTimingTracker

	hedgeErrorLimiter         *rate.Limiter
	hedgeErrorRateReservation *rate.Reservation

	orderStore     *core.OrderStore
	tradeCollector *core.TradeCollector

	askPriceHeartBeat, bidPriceHeartBeat *types.PriceHeartBeat

	// hedgeAccountSessions is the main hedge session and the other margin sessions used by
	// the hedge markets. It is set once in CrossRun, after the hedge markets are initialized.
	hedgeAccountSessions []*bbgo.ExchangeSession

	lastPrice fixedpoint.MutexValue

	lastQuote  *Quote
	quoteMutex sync.Mutex

	groupID uint32

	stopQuoteWorkerC chan struct{}
	quoteWorkerDoneC chan struct{}

	wg sync.WaitGroup

	reportProfitStatsRateLimiter *rate.Limiter
	circuitBreakerAlertLimiter   *rate.Limiter
	cooldownLogLimiter           *rate.Limiter

	logger logrus.FieldLogger

	metricsLabels prometheus.Labels

	sourceMarketDataConnectivity, sourceUserDataConnectivity *types.Connectivity
	connectivityGroup                                        *types.ConnectivityGroup

	// marketTradeStream is the trade stream of the source market (hedge market)
	marketTradeStream types.Stream

	makerBookStream, sourceBookStream types.Stream

	// lastAggregatedSignal stores the last aggregated signal with mutex
	// TODO: use float64 series instead, so that we can store history signal values
	lastAggregatedSignal MutexFloat64

	// lastSmoothedAggregatedSignal stores the last smoothed aggregated signal with mutex
	lastSmoothedAggregatedSignal MutexFloat64

	aggregatedSignalSeries    *types.Float64Series
	aggregatedSignalIndicator types.Float64Calculator

	// lastDirectionDivergence stores the latest D2 value
	lastDirectionDivergence MutexFloat64
	lastDirectionMean       MutexFloat64
	lastPSign               MutexFloat64

	positionStartedAt      *time.Time
	positionStartedAtMutex sync.Mutex

	// metricsCache
	cancelOrderDurationMetrics         prometheus.Observer
	aggregatedSignalMetrics            prometheus.Gauge
	askMarginMetrics, bidMarginMetrics prometheus.Gauge

	makerOrderPlacementDurationMetrics prometheus.Observer
	openOrderBidExposureInUsdMetrics   prometheus.Gauge
	openOrderAskExposureInUsdMetrics   prometheus.Gauge

	d2Metrics            prometheus.Gauge
	directionMeanMetrics prometheus.Gauge
	alignedWeightMetrics prometheus.Gauge

	splitHedgeBidHigherThanAskCounter prometheus.Counter
	splitHedgeWeightedBidPrice        prometheus.Gauge
	splitHedgeWeightedAskPrice        prometheus.Gauge

	simpleHedgeMode bool

	connectorManager *types.ConnectorManager

	profitChanged int64

	// pnlHistory is nil when profitReport is not configured
	pnlHistory *report.PnLHistory

	// equityCurve is nil when profitReport.equityCurve is not configured
	equityCurve *report.EquityCurve

	cooldownAt time.Time
}

func (s *Strategy) ID() string {
	return ID
}

func (s *Strategy) InstanceID() string {
	return strings.Join([]string{ID, s.Symbol}, ":")
}

func (s *Strategy) CrossSubscribe(sessions map[string]*bbgo.ExchangeSession) {
	sourceSession, ok := sessions[s.HedgeSession]
	if !ok {
		panic(fmt.Errorf("source session %s is not defined", s.HedgeSession))
	}

	sourceSession.Subscribe(types.KLineChannel, s.SourceSymbol, types.SubscribeOptions{Interval: "1m"})

	makerSession, ok := sessions[s.MakerExchange]
	if !ok {
		panic(fmt.Errorf("maker session %s is not defined", s.MakerExchange))
	}

	makerSession.Subscribe(types.KLineChannel, s.Symbol, types.SubscribeOptions{Interval: "1m"})

	if s.SignalConfigList != nil {
		for _, sig := range s.SignalConfigList.Signals {
			sig.Signal.Subscribe(sourceSession, s.SourceSymbol)
		}
	}

	subscribeFeeTokenMarkets(sourceSession)
	subscribeFeeTokenMarkets(makerSession)

	for _, sessionName := range s.splitHedgeSessionNames() {
		if ses, ok := sessions[sessionName]; ok {
			subscribeFeeTokenMarkets(ses)
		}
	}
}

func subscribeFeeTokenMarkets(session *bbgo.ExchangeSession) {
	subOpts := types.SubscribeOptions{Interval: "1m"}

	// feeTokenQuoteCurrency is quote currency we would like to convert fee token into.
	// it's the quote currency of the market, e.g. USDT if we are market making BTC/USDT.
	m, ok := findFeeTokenMarket(session, feeTokenQuoteCurrency)
	if ok {
		session.Subscribe(types.KLineChannel, m.Symbol, subOpts)
	}
}

func findFeeTokenMarket(session *bbgo.ExchangeSession, quoteCurrency string) (types.Market, bool) {
	markets := session.Markets()
	platformFeeToken := session.Exchange.PlatformFeeCurrency()
	if platformFeeToken == "" {
		platformFeeToken = "USD"
	}

	return markets.FindPair(platformFeeToken, quoteCurrency)
}

func updateFeeTokenPrice(session *bbgo.ExchangeSession, priceSolver *pricesolver.SimplePriceSolver, position *types.Position) {
	priceSolver.BindStream(session.MarketDataStream)

	market, ok := findFeeTokenMarket(session, feeTokenQuoteCurrency)
	if !ok {
		return
	}

	feeToken := session.Exchange.PlatformFeeCurrency()
	if feeToken == "" {
		feeToken = "USD"
	}

	session.MarketDataStream.OnKLineClosed(
		types.KLineWith(
			market.Symbol, types.Interval1m, func(k types.KLine) {
				log.Infof("fee token price update from %s: %s O:%s C:%s", session.Name, feeToken, k.Open, k.Close)

				if feePrice, ok := priceSolver.ResolvePrice(feeToken, feeTokenQuoteCurrency); ok {
					position.SetFeeAverageCost(feeToken, feePrice)
				}
			},
		),
	)
}

func aggregatePrice(pvs types.PriceVolumeSlice, requiredQuantity fixedpoint.Value) (price fixedpoint.Value) {
	if len(pvs) == 0 {
		price = fixedpoint.Zero
		return price
	}

	sumAmount := fixedpoint.Zero
	sumQty := fixedpoint.Zero
	for i := 0; i < len(pvs); i++ {
		pv := pvs[i]
		sumQty = sumQty.Add(pv.Volume)
		sumAmount = sumAmount.Add(pv.Volume.Mul(pv.Price))
		if sumQty.Compare(requiredQuantity) >= 0 {
			break
		}
	}

	return sumAmount.Div(sumQty)
}

func (s *Strategy) Initialize() error {
	s.stopQuoteWorkerC = make(chan struct{})
	s.quoteWorkerDoneC = make(chan struct{})

	s.bidPriceHeartBeat = types.NewPriceHeartBeat(priceUpdateTimeout)
	s.askPriceHeartBeat = types.NewPriceHeartBeat(priceUpdateTimeout)

	s.logger = logrus.WithFields(
		logrus.Fields{
			"symbol":      s.Symbol,
			"strategy":    ID,
			"strategy_id": s.InstanceID(),
		},
	)

	s.metricsLabels = prometheus.Labels{
		"strategy_type": ID,
		"strategy_id":   s.InstanceID(),
		"exchange":      s.MakerExchange,
		"symbol":        s.Symbol,
	}

	s.cancelOrderDurationMetrics = cancelOrderDurationMetrics.With(s.metricsLabels)
	s.aggregatedSignalMetrics = aggregatedSignalMetrics.With(s.metricsLabels)
	s.askMarginMetrics = askMarginMetrics.With(s.metricsLabels)
	s.bidMarginMetrics = bidMarginMetrics.With(s.metricsLabels)

	s.makerOrderPlacementDurationMetrics = makerOrderPlacementDurationMetrics.With(s.metricsLabels)
	s.openOrderBidExposureInUsdMetrics = openOrderBidExposureInUsdMetrics.With(s.metricsLabels)
	s.openOrderAskExposureInUsdMetrics = openOrderAskExposureInUsdMetrics.With(s.metricsLabels)

	s.d2Metrics = divergenceD2.With(s.metricsLabels)
	s.directionMeanMetrics = directionMean.With(s.metricsLabels)
	s.alignedWeightMetrics = directionAlignedWeight.With(s.metricsLabels)
	s.splitHedgeBidHigherThanAskCounter = splitHedgeBidHigherThanAskCounter.With(s.metricsLabels)
	s.splitHedgeWeightedBidPrice = splitHedgeWeightedBidPriceMetrics.With(s.metricsLabels)
	s.splitHedgeWeightedAskPrice = splitHedgeWeightedAskPriceMetrics.With(s.metricsLabels)

	if s.SignalReverseSideMargin != nil && s.SignalReverseSideMargin.Scale != nil {
		scale, err := s.SignalReverseSideMargin.Scale.Scale()
		if err != nil {
			return err
		}

		if solveErr := scale.Solve(); solveErr != nil {
			return solveErr
		}
	}

	if s.SignalTrendSideMarginDiscount != nil && s.SignalTrendSideMarginDiscount.Scale != nil {
		scale, err := s.SignalTrendSideMarginDiscount.Scale.Scale()
		if err != nil {
			return err
		}

		if solveErr := scale.Solve(); solveErr != nil {
			return solveErr
		}
	}

	if s.DelayedHedge != nil && s.DelayedHedge.DynamicDelayScale != nil {
		if scale, _ := s.DelayedHedge.DynamicDelayScale.Scale(); scale != nil {
			if err := scale.Solve(); err != nil {
				return err
			}
		}
	}

	if s.AggregatedSignal != nil && s.AggregatedSignal.SmoothingWindow > 0 {
		s.aggregatedSignalSeries = types.NewFloat64Series()
		s.aggregatedSignalIndicator = indicatorv2.NewSmoothedIndicator(s.aggregatedSignalSeries, 0, s.AggregatedSignal.SmoothingWindow, s.AggregatedSignal.SmoothingType)
	}

	s.positionExposure = bbgo.NewPositionExposure(s.Symbol)
	s.positionExposure.SetLogger(s.logger)
	s.positionExposure.SetMetricsLabels(ID, s.InstanceID(), s.MakerExchange, s.Symbol)
	if s.SignalConfigList != nil {
		for _, sig := range s.SignalConfigList.Signals {
			s.logger.Infof("using signal provider: %s", sig)
		}
	}

	// initialize connector manager
	s.connectorManager = types.NewConnectorManager()
	return nil
}

func (s *Strategy) PrintConfig(f io.Writer, pretty bool, withColor ...bool) {
	var tableStyle *table.Style
	if pretty {
		tableStyle = style.NewDefaultTableStyle()
	}

	dynamic.PrintConfig(s, f, tableStyle, len(withColor) > 0 && withColor[0], dynamic.DefaultWhiteList()...)
}

// setPositionStartTime sets the position start time only if it's not set
func (s *Strategy) setPositionStartTime(now time.Time) {
	s.positionStartedAtMutex.Lock()
	if s.positionStartedAt == nil {
		s.positionStartedAt = &now
	}

	s.positionStartedAtMutex.Unlock()
}

func (s *Strategy) resetPositionStartTime() {
	s.positionStartedAtMutex.Lock()
	s.positionStartedAt = nil
	s.positionStartedAtMutex.Unlock()
}

func (s *Strategy) setLastQuote(quote *Quote) {
	s.quoteMutex.Lock()
	s.lastQuote = quote
	s.quoteMutex.Unlock()
}

func (s *Strategy) getLastQuote() (quote *Quote) {
	s.quoteMutex.Lock()
	quote = s.lastQuote
	s.quoteMutex.Unlock()
	return quote
}

func (s *Strategy) getPositionHoldingPeriod(now time.Time) (time.Duration, bool) {
	s.positionStartedAtMutex.Lock()
	startedAt := s.positionStartedAt
	s.positionStartedAtMutex.Unlock()

	if startedAt == nil || startedAt.IsZero() {
		return 0, false
	}

	return now.Sub(*startedAt), true
}

func (s *Strategy) applySignalMargin(ctx context.Context, quote *Quote) error {
	sig := s.lastSmoothedAggregatedSignal.Get()
	if sig == 0.0 {
		return nil
	}

	signalAbs := math.Abs(sig)

	var trendSideMarginDiscount, reverseSideMargin float64
	var trendSideMarginDiscountFp, reverseSideMarginFp fixedpoint.Value
	if s.SignalTrendSideMarginDiscount != nil && s.SignalTrendSideMarginDiscount.Enabled {
		trendSideMarginScale, err := s.SignalTrendSideMarginDiscount.Scale.Scale()
		if err != nil {
			return err
		}

		if signalAbs > s.SignalTrendSideMarginDiscount.Threshold {
			// trendSideMarginDiscount is the discount for the trend side margin
			trendSideMarginDiscount = trendSideMarginScale.Call(math.Abs(sig))
			trendSideMarginDiscountFp = fixedpoint.NewFromFloat(trendSideMarginDiscount)

			if sig > 0.0 {
				quote.BidMargin = quote.BidMargin.Sub(trendSideMarginDiscountFp)
			} else if sig < 0.0 {
				quote.AskMargin = quote.AskMargin.Sub(trendSideMarginDiscountFp)
			}
		}
	}

	if s.SignalReverseSideMargin != nil && s.SignalReverseSideMargin.Enabled {
		reverseSideMarginScale, err := s.SignalReverseSideMargin.Scale.Scale()
		if err != nil {
			return err
		}

		if signalAbs > s.SignalReverseSideMargin.Threshold {
			reverseSideMargin = reverseSideMarginScale.Call(math.Abs(sig))
			reverseSideMarginFp = fixedpoint.NewFromFloat(reverseSideMargin)
			if sig < 0.0 {
				quote.BidMargin = quote.BidMargin.Add(reverseSideMarginFp)
			} else if sig > 0.0 {
				quote.AskMargin = quote.AskMargin.Add(reverseSideMarginFp)
			}
		}
	}

	s.logger.Infof(
		"signal margin params: signal = %f, reverseSideMargin = %f, trendSideMarginDiscount = %f", sig,
		reverseSideMargin, trendSideMarginDiscount,
	)

	s.logger.Infof(
		"calculated signal margin: signal = %f, askMargin = %s, bidMargin = %s",
		sig,
		quote.AskMargin,
		quote.BidMargin,
	)

	if s.MinMargin != nil {
		quote.AskMargin = fixedpoint.Max(*s.MinMargin, quote.AskMargin)
		quote.BidMargin = fixedpoint.Max(*s.MinMargin, quote.BidMargin)
	}

	s.logger.Infof(
		"final signal margin: signal = %f, askMargin = %s, bidMargin = %s",
		sig,
		quote.AskMargin,
		quote.BidMargin,
	)

	// Optional: direction-divergence (D2) widener
	if s.EnableDirectionDivergence {
		signals, weights, derr := s.collectSignalsAndWeights(ctx)
		if derr != nil {
			s.logger.WithError(derr).Warnf("collectSignalsAndWeights error; skipping D2 widen")
			return nil
		}
		m, pSign, D2 := DirectionDivergence(signals, weights, s.DivergenceTau, s.DivergenceEpsM)
		s.lastDirectionDivergence.Set(D2)
		if s.d2Metrics != nil {
			s.d2Metrics.Set(D2)
		}
		if s.directionMeanMetrics != nil {
			s.directionMeanMetrics.Set(m)
		}
		if s.alignedWeightMetrics != nil {
			s.alignedWeightMetrics.Set(pSign)
		}

		// widen both sides proportionally to D2: margin *= (1 + k*D2)
		k := s.DivergenceMarginK
		if k <= 0 {
			k = 1.5
		}

		scale := 1.0 + k*D2
		if scale < 1.0 {
			scale = 1.0
		}

		quote.AskMargin = quote.AskMargin.Mul(fixedpoint.NewFromFloat(scale))
		quote.BidMargin = quote.BidMargin.Mul(fixedpoint.NewFromFloat(scale))

		s.logger.Infof("D2 widen applied: m=%.4f p_sign=%.3f D2=%.3f scale=%.3f askMargin=%s bidMargin=%s",
			m, pSign, D2, scale, quote.AskMargin, quote.BidMargin)

		// If consensus is long (m>0) and D2 is high, you may choose to be more conservative on the short side.
		// Here we only log the suggestion to keep behavior transparent; you can wire this to disable one side if desired.
		if m > 0 && D2 >= 0.6 {
			s.logger.Infof("high divergence against mean-long: consider single-sided quoting (disable ask) or set very wide protection spread")
		} else if m < 0 && D2 >= 0.6 {
			s.logger.Infof("high divergence against mean-short: consider single-sided quoting (disable bid) or set very wide protection spread")
		}
	}

	return nil
}

// --- Direction divergence helpers (D2) ---

// signf returns -1 for negative, 0 for zero, +1 for positive
func signf(x float64) int {
	switch {
	case x > 0:
		return +1
	case x < 0:
		return -1
	default:
		return 0
	}
}

// normalizeWeightsFloat returns non-negative weights that sum to 1.
// If all weights are non-positive or the slice is empty, it falls back to equal weights.
func normalizeWeightsFloat(w []float64) []float64 {
	n := len(w)
	out := make([]float64, n)
	if n == 0 {
		return out
	}
	sum := 0.0
	for _, v := range w {
		if v > 0 {
			sum += v
		}
	}
	if sum <= 0 {
		for i := range out {
			out[i] = 1.0 / float64(n)
		}
		return out
	}
	for i, v := range w {
		if v <= 0 {
			out[i] = 0
		} else {
			out[i] = v / sum
		}
	}
	return out
}

// collectSignalsAndWeights gathers the current normalized signal values and their raw weights from SignalConfigList.
// Signals equal to 0.0 are ignored (treated as "no vote").
func (s *Strategy) collectSignalsAndWeights(ctx context.Context) (signals []float64, weights []float64, err error) {
	if s.SignalConfigList == nil {
		return nil, nil, nil
	}
	for _, sw := range s.SignalConfigList.Signals {
		val, e := sw.Signal.CalculateSignal(ctx)
		if e != nil {
			return nil, nil, e
		}
		if val == 0.0 {
			continue
		}
		signals = append(signals, val)
		if sw.Weight > 0 {
			weights = append(weights, sw.Weight)
		} else {
			weights = append(weights, 1.0)
		}
	}
	return signals, weights, nil
}

// TODO: move this AggregateSignal to the signal package
func (s *Strategy) AggregateSignal(ctx context.Context) (float64, error) {
	if s.SignalConfigList == nil {
		return 0.0, nil
	}
	sum := 0.0
	voters := 0.0
	for _, signalWrapper := range s.SignalConfigList.Signals {
		sig, err := signalWrapper.Signal.CalculateSignal(ctx)
		if err != nil {
			return 0, err
		} else if sig == 0.0 {
			continue
		}

		if signalWrapper.Weight > 0.0 {
			sum += sig * signalWrapper.Weight
			voters += signalWrapper.Weight
		} else {
			sum += sig
			voters++
		}
	}

	if sum == 0.0 || voters == 0.0 {
		return 0.0, nil
	}

	return sum / voters, nil
}

// getInitialLayerQuantity returns the initial quantity for the layer
// i is the layer index, starting from 0
func (s *Strategy) getInitialLayerQuantity(i int, price fixedpoint.Value) (fixedpoint.Value, error) {
	if s.QuantityScale != nil {
		qf, err := s.QuantityScale.Scale(i + 1)
		if err != nil {
			return fixedpoint.Zero, fmt.Errorf("quantityScale error: %w", err)
		}

		if s.UseQuoteQuantity && price.Sign() > 0 {
			// the quantity scale is in quote currency -> convert to base currency
			qf = qf / price.Float64()
		}

		s.logger.Infof("%s scaling bid #%d quantity to %f", s.Symbol, i+1, qf)

		// override the default quantity
		return fixedpoint.NewFromFloat(qf), nil
	}

	q := s.Quantity
	if s.UseQuoteQuantity && price.Sign() > 0 {
		// s.Quantity is in quote currency -> convert to base currency
		q = q.Div(price)
	}

	if s.QuantityMultiplier.Sign() > 0 && i > 0 {
		q = fixedpoint.NewFromFloat(
			q.Float64() * math.Pow(
				s.QuantityMultiplier.Float64(), float64(i),
			),
		)
	}

	// fallback to the fixed quantity
	return q, nil
}

func (s *Strategy) allowMarginHedge(
	session *bbgo.ExchangeSession,
	minMarginLevel, maxHedgeAccountLeverage fixedpoint.Value,
	makerSide types.SideType,
) (bool, fixedpoint.Value) {
	// a simple guard
	if !session.Margin {
		return false, fixedpoint.Zero
	}

	zero := fixedpoint.Zero

	hedgeAccount := session.GetAccount()
	if hedgeAccount.MarginLevel.IsZero() || minMarginLevel.IsZero() {
		return false, zero
	}

	lastPrice := s.lastPrice.Get()
	if lastPrice.IsZero() {
		return false, zero
	}

	marginInfoUpdater := session.GetMarginInfoUpdater()
	market := s.hedgeMarket

	// debtQuota is the quota with minimal margin level
	var debtQuota = fixedpoint.Zero
	if workerHandle := sessionworker.Get(session, debtQuotaWorkerID); workerHandle != nil {
		if val := workerHandle.Value(); val != nil {
			if rst, ok := val.(*DebtQuotaResult); ok {
				debtQuota = rst.Quota(minMarginLevel, maxHedgeAccountLeverage)
			} else {
				s.logger.Warnf("unable to assert debt quota result from session: %+v", val)
			}
		}
	}

	// if the margin level is higher than the minimal margin level,
	// we can hedge the position, but we need to check the debt quota
	if hedgeAccount.MarginLevel.Compare(minMarginLevel) > 0 {
		if debtQuota.Sign() <= 0 {
			return false, zero
		}

		switch makerSide {
		case types.SideTypeBuy:
			// When maker side == buy, we need to return how much quote asset we can use to place the buy order
			// Debt quota is in USD, so we can assign it directly
			maxBuyableQuote := debtQuota

			// Why not use Available + MaxBorrowable?
			// Have considered it, but we calculate our own debt quota that is intentionally smaller than maxBorrowable.
			// Because if we used maxBorrowable, we would be leveraging to the maximum limit.
			// For example:
			// - The hard leverage limit might be 5x.
			// - But our soft leverage target is 3x.
			// - Our debt quota is calculated using the soft leverage of 3x.
			// - Using maxBorrowable + available would max out the leverage which is too risky.
			if marginInfoUpdater != nil {
				maxBorrowable, hasMaxBorrowable := marginInfoUpdater.GetMaxBorrowable(market.BaseCurrency)
				if hasMaxBorrowable {
					maxBuyableQuote = fixedpoint.Min(maxBuyableQuote, maxBorrowable.Mul(lastPrice))
				}
			}

			// Using Max() should be correct here because this only calculates the hedge side balance
			// The maker side balance will be limited by taking the minimum value later
			// When maxBorrowable = 0 and there is Available balance, it means maker can use Available for hedging
			// When maxBorrowable = 10 and Available = 5, we can still place 10 because we can:
			// - spot sell 5 first
			// - borrow another 5
			// But when this goes back to the caller,
			// it will take the minimum value with maker balance (this is what the AI doesn't understand)
			bal, hasBal := hedgeAccount.Balance(market.BaseCurrency)
			if hasBal {
				maxBuyableQuote = fixedpoint.Max(maxBuyableQuote, bal.Available.Mul(lastPrice))
			}

			return true, maxBuyableQuote

		case types.SideTypeSell:
			// When maker side == sell, we need to return how much base asset we can use to place the sell order
			// Debt quota is in USD, so we need to convert it to base asset amount with lastPrice
			maxSellable := debtQuota.Div(lastPrice)

			if marginInfoUpdater != nil {
				maxBorrowable, hasMaxBorrowable := marginInfoUpdater.GetMaxBorrowable(market.QuoteCurrency)
				if hasMaxBorrowable {
					maxSellable = fixedpoint.Min(maxSellable, maxBorrowable.Div(lastPrice))
				}
			}

			// Ditto, using Max() here should be correct because this only calculates the hedge side balance
			bal, hasBal := hedgeAccount.Balance(market.QuoteCurrency)
			if hasBal {
				maxSellable = fixedpoint.Max(maxSellable, bal.Available.Div(lastPrice))
			}

			return true, maxSellable
		}

		return true, zero
	}

	// makerSide here is the makerSide of maker
	// if the margin level is too low, check if we can hedge the position with repayments to reduce the position
	quoteBal, _ := hedgeAccount.Balance(s.hedgeMarket.QuoteCurrency)
	baseBal, _ := hedgeAccount.Balance(s.hedgeMarket.BaseCurrency)

	switch makerSide {
	case types.SideTypeBuy:
		if baseBal.Available.IsZero() {
			return false, zero
		}

		quota := baseBal.Available.Mul(lastPrice)

		// for buy orders, we need to check if we can repay the quoteBal asset via selling the base balance
		quoteDebt := quoteBal.Debt()
		if quoteDebt.Sign() > 0 {
			return true, fixedpoint.Min(quota, quoteDebt)
		}

		return false, zero

	case types.SideTypeSell:
		if quoteBal.Available.IsZero() {
			return false, zero
		}

		quota := quoteBal.Available.Div(lastPrice)

		baseDebt := baseBal.Debt()
		if baseDebt.Sign() > 0 {
			// return how much quote bal amount we can use to place the buy order
			return true, fixedpoint.Min(quota, baseDebt)
		}

		return false, zero
	}

	return false, zero
}

func (s *Strategy) updateQuote(ctx context.Context) error {
	// In dry-run mode we never place maker orders, so there is nothing to cancel;
	// skip the cancel call entirely to avoid touching the exchange.
	if !s.DryRun {
		cancelMakerOrdersProfile := timeprofile.Start("cancelMakerOrders")
		activeOrders := s.activeMakerOrders.Orders()
		recordSendCancelOrders(s.orderTimingTracker, time.Now(), activeOrders...)
		if err := s.activeMakerOrders.GracefulCancel(ctx, s.makerSession.Exchange); err != nil {
			s.logger.Warnf("there are some %s orders not canceled, skipping placing maker orders", s.Symbol)
			s.activeMakerOrders.Print()
			return nil
		}
		s.cancelOrderDurationMetrics.Observe(float64(cancelMakerOrdersProfile.Stop().Milliseconds()))
	}

	// no-borrowable cooldown gate: cooldownAt is the start time of an active
	// cooldown (zero = not cooling down). While cooling down, skip quoting
	// entirely; once the window elapses, reset and resume this cycle.
	if s.NoBorrowableCooldown.Duration() > 0 && !s.cooldownAt.IsZero() {
		if time.Since(s.cooldownAt) < s.NoBorrowableCooldown.Duration() {
			if s.cooldownLogLimiter.Allow() {
				s.logger.Warnf("%s in no-borrowable cooldown (started %s ago), skip quoting",
					s.Symbol, time.Since(s.cooldownAt))
			}
			return nil
		}

		s.cooldownAt = time.Time{}
	}

	if !s.isHedgeAvailable() {
		s.logger.Warnf("no hedge session/market is available, skipping update quote")
		return nil
	}

	if !s.makerSession.Connectivity.IsConnected() {
		s.logger.Warnf("maker session is disconnected, skipping update quote")
		return nil
	}

	if s.activeMakerOrders.NumOfOrders() > 0 {
		s.logger.Warnf("unable to cancel all %s orders, skipping placing maker orders", s.Symbol)
		return nil
	}

	// after canceling maker orders, check whether the hedge base asset is
	// borrowable. If not, enter a cooldown and skip placing new orders this
	// cycle; following calls back off via the cooldown gate above.
	if s.NoBorrowableCooldown.Duration() > 0 && s.cooldownAt.IsZero() {
		if result := getBorrowableAssetResult(s.hedgeSession, s.hedgeMarket, s.logger); result != nil && !result.BaseBorrowable {
			s.cooldownAt = time.Now()
			s.logger.Warnf("%s hedge base %s not borrowable on %s, entering %s no-borrowable cooldown",
				s.Symbol, s.hedgeMarket.BaseCurrency, s.hedgeSession.Name, s.NoBorrowableCooldown.Duration())
			return nil
		}
	}

	sig, err := s.AggregateSignal(ctx)
	if err != nil {
		return err
	}

	s.logger.Infof("aggregated signal: %f", sig)
	s.lastAggregatedSignal.Set(sig)
	s.aggregatedSignalMetrics.Set(sig)

	smoothedSig := sig
	if s.aggregatedSignalIndicator != nil {
		s.aggregatedSignalSeries.PushAndEmit(sig)
		smoothedSig = s.aggregatedSignalIndicator.(types.Series).Index(0)
	}
	s.lastSmoothedAggregatedSignal.Set(smoothedSig)

	now := time.Now()
	if s.CircuitBreaker != nil {
		if reason, halted := s.CircuitBreaker.IsHalted(now); halted {
			instance := s.InstanceID()

			s.logger.Warnf("strategy %s is halted, reason: %s", instance, reason)

			if s.circuitBreakerAlertLimiter.AllowN(now, 1) {
				bbgo.Notify("Strategy %s is halted, reason: %s", instance, reason)
			}

			// make sure spread maker order is canceled
			if s.SpreadMaker != nil && s.SpreadMaker.Enabled {
				s.cancelSpreadMakerOrderAndReturnCoveredPos(ctx)
			}

			return nil
		}
	}

	bestBidPrice := fixedpoint.Zero
	bestAskPrice := fixedpoint.Zero

	if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		bestBid, bestAsk, hasPrice := s.SyntheticHedge.GetQuotePrices()
		if !hasPrice {
			s.logger.Warnf("no valid price, skip quoting")
			return nil
		}

		bestBidPrice = bestBid
		bestAskPrice = bestAsk
	} else if s.SplitHedge != nil && s.SplitHedge.Enabled {
		hasPrice := false
		bestBidPrice, bestAskPrice, hasPrice = s.SplitHedge.GetBalanceWeightedQuotePrice()
		if hasPrice && !bestBidPrice.IsZero() && !bestAskPrice.IsZero() {
			s.splitHedgeWeightedBidPrice.Set(bestBidPrice.Float64())
			s.splitHedgeWeightedAskPrice.Set(bestAskPrice.Float64())

			if bestBidPrice.Compare(bestAskPrice) > 0 {
				s.splitHedgeBidHigherThanAskCounter.Inc()
				s.logger.Warnf("split hedge bid price %s is higher than ask price %s, adjust bid price by tick size %s",
					bestBidPrice.String(), bestAskPrice.String(),
					s.makerMarket.TickSize)
				bestBidPrice = bestAskPrice.Sub(s.makerMarket.TickSize)
			}
		}

	} else {
		if m := s.SourceBookUpdateMonitor; m != nil && m.Enabled && m.ReconnectIfStale(now) {
			s.logger.Warnf("source book (%s) is stale, reconnecting its stream", s.hedgeSession.Name)
		}

		bestBid, bestAsk, hasPrice := s.sourceBook.BestBidAndAsk()
		if !hasPrice {
			s.logger.Warnf("no valid price, skip quoting")
			return nil
		}

		bookLastUpdateTime := s.sourceBook.LastUpdateTime()
		if _, err := s.bidPriceHeartBeat.Update(bestBid); err != nil {
			if raiseWarningLevelLimiter.Allow() {
				s.logger.WithError(err).Warnf(
					"quote update error, %s price not updating, order book last update: %s ago",
					s.Symbol,
					time.Since(bookLastUpdateTime),
				)
			} else {
				s.logger.WithError(err).Errorf(
					"quote update error persists, %s price not updating for a while, order book last update: %s ago",
					s.Symbol,
					time.Since(bookLastUpdateTime),
				)
			}

			s.hedgeSession.MarketDataStream.Reconnect()
			s.sourceBook.Reset()
			return err
		}

		if _, err := s.askPriceHeartBeat.Update(bestAsk); err != nil {
			if raiseWarningLevelLimiter.Allow() {
				s.logger.WithError(err).Warnf(
					"quote update error, %s price not updating, order book last update: %s ago",
					s.Symbol,
					time.Since(bookLastUpdateTime),
				)
			} else {
				s.logger.WithError(err).Errorf(
					"quote update error persists, %s price not updating for a while, order book last update: %s ago",
					s.Symbol,
					time.Since(bookLastUpdateTime),
				)
			}

			s.hedgeSession.MarketDataStream.Reconnect()
			s.sourceBook.Reset()
			return err
		}

		bestBidPrice = bestBid.Price
		bestAskPrice = bestAsk.Price
	}

	if bestBidPrice.Compare(bestAskPrice) > 0 {
		return fmt.Errorf(
			"best bid price %f is higher than best ask price %f, skip quoting",
			bestBidPrice.Float64(),
			bestAskPrice.Float64(),
		)
	}

	// use mid-price for the last price
	midPrice := bestBidPrice.Add(bestAskPrice).Div(two)
	s.lastPrice.Set(midPrice)
	s.priceSolver.Update(s.Symbol, midPrice)

	var disableMakerBid = false
	var disableMakerAsk = false

	// check maker's balance quota
	// we load the balances from the account while we're generating the orders,
	// the balance may have a chance to be deducted by other strategies or manual orders submitted by the user
	makerAccount := s.makerSession.GetAccount()

	makerQuota := &bbgo.QuotaTransaction{}
	if b, ok := makerAccount.Balance(s.makerMarket.BaseCurrency); ok {
		if s.makerMarket.IsDustQuantity(b.Available, s.lastPrice.Get()) {
			disableMakerAsk = true
			s.logger.Infof("%s maker ask disabled: insufficient base balance %s", s.Symbol, b.String())
		} else {
			makerQuota.BaseAsset.Add(b.Available)
		}
	} else {
		disableMakerAsk = true
		s.logger.Infof("%s maker ask disabled: base balance %s not found", s.Symbol, b.String())
	}

	if b, ok := makerAccount.Balance(s.makerMarket.QuoteCurrency); ok {
		if b.Available.Compare(s.makerMarket.MinNotional) > 0 {
			if s.MaxQuoteQuotaRatio.Sign() > 0 {
				quoteAvailable := b.Total().Mul(s.MaxQuoteQuotaRatio)
				makerQuota.QuoteAsset.Add(quoteAvailable)
			} else {
				// use all quote balances as much as possible
				makerQuota.QuoteAsset.Add(b.Available)
			}

		} else {
			disableMakerBid = true
			s.logger.Infof("%s maker bid disabled: insufficient quote balance %s", s.Symbol, b.String())
		}
	} else {
		disableMakerBid = true
		s.logger.Infof("%s maker bid disabled: quote balance %s not found", s.Symbol, b.String())
	}

	s.logger.Infof("maker quota: %+v", makerQuota)

	div2 := s.lastDirectionDivergence.Get()
	mean := s.lastDirectionMean.Get()

	// compute size scale from D2
	sizeScale := 1.0
	if s.EnableDirectionDivergence && s.DivergenceSizeK > 0 {
		sz := 1.0 - s.DivergenceSizeK*div2
		if sz < 0 {
			sz = 0
		}
		sizeScale = sz
	}

	if s.EnableDirectionDivergence && s.DivergenceDisableThreshold > 0 {
		if div2 >= s.DivergenceDisableThreshold {
			if mean > 0 {
				// consensus long disable the short side ask
				disableMakerAsk = true
				s.logger.Infof("auto-disable ASK: D2=%.3f >= %.3f with mean>0", div2, s.DivergenceDisableThreshold)
			} else if mean < 0 {
				// consensus short disable the long side bid
				disableMakerBid = true
				s.logger.Infof("auto-disable BID: D2=%.3f >= %.3f with mean<0", div2, s.DivergenceDisableThreshold)
			}
		}
	}

	// if
	//  1) the source session is a margin session
	//  2) the min margin level is configured
	//  3) the hedge account's margin level is lower than the min margin level
	hedgeAccount := s.hedgeSession.GetAccount()
	hedgeQuota := &bbgo.QuotaTransaction{}

	if s.hedgeSession.Margin &&
		!s.MinMarginLevel.IsZero() &&
		!hedgeAccount.MarginLevel.IsZero() {

		if hedgeAccount.MarginLevel.Compare(s.MinMarginLevel) < 0 {
			s.logger.Warnf(
				"hedge account margin level %s is less then the min margin level %s, trying to repay the debts...",
				hedgeAccount.MarginLevel.String(),
				s.MinMarginLevel.String(),
			)

			tryToRepayDebts(ctx, s.hedgeSession)
		} else {
			s.logger.Infof(
				"hedge account margin level %s is greater than the min margin level %s, calculating the net value",
				hedgeAccount.MarginLevel.String(),
				s.MinMarginLevel.String(),
			)
		}

		allowMakerBuy, bidQuota := s.allowMarginHedge(s.hedgeSession, s.MinMarginLevel, s.MaxHedgeAccountLeverage, types.SideTypeBuy)
		if allowMakerBuy {
			hedgeQuota.BaseAsset.Add(bidQuota.Div(bestBidPrice))
		} else {
			s.logger.Warnf("margin hedge sell is disabled, disabling maker bid orders...")
			disableMakerBid = true
		}

		allowMakerSell, sellQuota := s.allowMarginHedge(s.hedgeSession, s.MinMarginLevel, s.MaxHedgeAccountLeverage, types.SideTypeSell)
		if allowMakerSell {
			hedgeQuota.QuoteAsset.Add(sellQuota.Mul(bestAskPrice))
		} else {
			s.logger.Warnf("margin hedge buy is disabled, disabling maker ask orders...")
			disableMakerAsk = true
		}

		if disableMakerBid && disableMakerAsk {
			tryToRepayDebts(ctx, s.hedgeSession)
		}
	} else {
		if b, ok := hedgeAccount.Balance(s.hedgeMarket.BaseCurrency); ok {
			// to make bid orders, we need enough base asset in the foreign makerExchange,
			// if the base asset balance is not enough for selling
			if b.Available.Compare(s.hedgeMarket.MinQuantity) > 0 {
				hedgeQuota.BaseAsset.Add(b.Available)
			} else {
				s.logger.Warnf("%s maker bid disabled: insufficient hedge base balance %s", s.Symbol, b.String())
				disableMakerBid = true
			}
		}

		if b, ok := hedgeAccount.Balance(s.hedgeMarket.QuoteCurrency); ok {
			// to make ask orders, we need enough quote asset in the foreign makerExchange,
			// if the quote asset balance is not enough for buying
			if s.StopHedgeQuoteBalance.Sign() > 0 {
				minAvailable := s.StopHedgeQuoteBalance.Add(s.hedgeMarket.MinNotional)
				if b.Available.Compare(minAvailable) > 0 {
					hedgeQuota.QuoteAsset.Add(b.Available.Sub(minAvailable))
				} else {
					s.logger.Warnf("%s maker ask disabled: insufficient hedge quote balance %s", s.Symbol, b.String())
					disableMakerAsk = true
				}
			} else if b.Available.Compare(s.hedgeMarket.MinNotional) > 0 {
				hedgeQuota.QuoteAsset.Add(b.Available)
			} else {
				s.logger.Warnf("%s maker ask disabled: insufficient hedge quote balance %s", s.Symbol, b.String())
				disableMakerAsk = true
			}
		}
	}

	if s.StopHedgeBaseBalance.Sign() > 0 {
		minAvailable := s.StopHedgeBaseBalance.Add(s.hedgeMarket.MinQuantity)
		b, ok := hedgeAccount.Balance(s.hedgeMarket.BaseCurrency)
		if !ok || b.Available.Compare(minAvailable) < 0 {
			s.logger.Warnf("%s maker bid disabled: insufficient hedge base balance %s < stop %s", s.Symbol, b.String(), s.StopHedgeBaseBalance.String())
			disableMakerBid = true
		}
	}

	// if max exposure position is configured, we should not:
	// 1. place bid orders when we already bought too much
	// 2. place ask orders when we already sold too much
	if s.MaxExposurePosition.Sign() > 0 {
		pos := s.Position.GetBase()

		if pos.Compare(s.MaxExposurePosition.Neg()) <= 0 {
			// stop sell if we over-sell
			disableMakerAsk = true
			s.logger.Warnf(
				"%s ask maker is disabled: %f exceeded max exposure %f", s.Symbol, pos.Float64(),
				s.MaxExposurePosition.Float64(),
			)
		} else if pos.Compare(s.MaxExposurePosition) >= 0 {
			// stop buy if we over buy
			disableMakerBid = true
			s.logger.Warnf(
				"%s bid maker is disabled: %f exceeded max exposure %f", s.Symbol, pos.Float64(),
				s.MaxExposurePosition.Float64(),
			)
		}
	}

	if disableMakerAsk && disableMakerBid {
		s.logger.Warnf("%s bid/ask maker is disabled", s.Symbol)
		return nil
	}

	var orderType = types.OrderTypeLimit
	if s.MakerOnly {
		orderType = types.OrderTypeLimitMaker
	}

	quote := &Quote{
		BestBidPrice: bestBidPrice,
		BestAskPrice: bestAskPrice,
		BidMargin:    s.BidMargin,
		AskMargin:    s.AskMargin,
		BidLayerPips: s.Pips,
		AskLayerPips: s.Pips,
	}

	if s.EnableSignalMargin {
		if err := s.applySignalMargin(ctx, quote); err != nil {
			s.logger.WithError(err).Errorf("unable to apply signal margin")
		}
	}

	s.setLastQuote(quote)

	bidExposureInUsd := fixedpoint.Zero
	askExposureInUsd := fixedpoint.Zero

	s.bidMarginMetrics.Set(quote.BidMargin.Float64())
	s.askMarginMetrics.Set(quote.AskMargin.Float64())

	if s.EnableArbitrage {
		done, err := s.tryArbitrage(ctx, quote, disableMakerBid, disableMakerAsk)
		if err != nil {
			s.logger.WithError(err).Errorf("unable to arbitrage")
		} else if done {
			return nil
		}
	}

	sourceBook := s.sourceBook.CopyDepth(10)
	if valid, err := sourceBook.IsValid(); !valid {
		s.logger.WithError(err).Errorf("%s invalid copied order book, skip quoting: %v", s.Symbol, err)
		return err
	}

	// get bid price from best price by default
	bidSourcePricer := pricer.FromBestPrice(types.SideTypeBuy, s.sourceBook)
	coverBidDepth := nopCover

	// if depth price is enabled, replace the default best pricing
	if s.UseDepthPrice {
		bidCoveredDepth := pricer.NewCoveredDepth(s.depthSourceBook, types.SideTypeBuy, s.DepthQuantity, s.UseQuoteQuantity)
		bidSourcePricer = bidCoveredDepth.Pricer()
		coverBidDepth = bidCoveredDepth.Cover
	}

	bidPriceSpread := pricer.Compose(
		pricer.ApplyMargin(types.SideTypeBuy, quote.BidMargin),
		pricer.ApplyFeeRate(types.SideTypeBuy, s.makerSession.MakerFeeRate),
		pricer.AdjustByTick(types.SideTypeBuy, quote.BidLayerPips, s.makerMarket.TickSize),
	)
	bidPricer := pricer.Compose(append([]pricer.Pricer{bidSourcePricer}, bidPriceSpread)...)

	askSourcePricer := pricer.FromBestPrice(types.SideTypeSell, s.sourceBook)
	coverAskDepth := nopCover
	if s.UseDepthPrice {
		askCoveredDepth := pricer.NewCoveredDepth(s.depthSourceBook, types.SideTypeSell, s.DepthQuantity, s.UseQuoteQuantity)
		coverAskDepth = askCoveredDepth.Cover
		askSourcePricer = askCoveredDepth.Pricer()
	}

	askPriceSpread := pricer.Compose(
		pricer.ApplyMargin(types.SideTypeSell, quote.AskMargin),
		pricer.ApplyFeeRate(types.SideTypeSell, s.makerSession.MakerFeeRate),
		pricer.AdjustByTick(types.SideTypeSell, quote.AskLayerPips, s.makerMarket.TickSize),
	)
	askPricer := pricer.Compose(append([]pricer.Pricer{askSourcePricer}, askPriceSpread)...)

	// build up maker orders
	var submitOrders []types.SubmitOrder

	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		s.logger.Infof("%s splitHedge source price ask/bid = %s/%s (%s)", s.Symbol, bestAskPrice.String(), bestBidPrice.String(), calculateSpread(bestAskPrice, bestBidPrice).Percentage())

		disableMakerBid, disableMakerAsk = s.splitHedgeBorrowableCheck(disableMakerBid, disableMakerAsk)

		if !disableMakerBid {
			for i := 0; i < s.NumLayers; i++ {
				bidPrice := bidPriceSpread(i, bestBidPrice)
				if bidPrice.IsZero() {
					s.logger.Warnf("no valid bid price, skip quoting")
					break
				}

				quotePrice := fixedpoint.Zero
				if s.UseQuoteQuantity {
					quotePrice = bidPrice
				}
				bidQuantity, err := s.getInitialLayerQuantity(i, quotePrice)
				if err != nil {
					return err
				}

				// apply D2 size scale
				if sizeScale < 1.0 {
					bidQuantity = bidQuantity.Mul(fixedpoint.NewFromFloat(sizeScale))
				}

				if i == 0 {
					s.logger.Infof("maker best bid price %f", bidPrice.Float64())
					makerBestBidPriceMetrics.With(s.metricsLabels).Set(bidPrice.Float64())
				}

				requiredQuote := s.makerMarket.TruncateQuoteQuantity(bidQuantity.Mul(bidPrice))

				if requiredQuote.Compare(makerQuota.QuoteAsset.Available) > 0 {
					s.logger.Infof("%s maker quote balance %s is not enough for bid layer %d (required %s), skip remaining bid layers",
						s.Symbol, makerQuota.QuoteAsset.Available.String(), i, requiredQuote.String())
					break
				}

				bidQuantity = s.makerMarket.TruncateQuantity(requiredQuote.Div(bidPrice))

				if s.makerMarket.IsDustQuantity(bidQuantity, bidPrice) {
					continue
				}

				// if we bought, then we need to sell the base from the hedge session
				// if the hedge session is a margin session, we don't need to lock the base asset
				if makerQuota.QuoteAsset.Lock(requiredQuote) &&
					(s.DryRun || (s.hedgeSession.Margin || hedgeQuota.BaseAsset.Lock(bidQuantity))) {

					submitOrders = append(
						submitOrders, types.SubmitOrder{
							Symbol:      s.Symbol,
							Market:      s.makerMarket,
							Type:        orderType,
							Side:        types.SideTypeBuy,
							Price:       bidPrice,
							Quantity:    bidQuantity,
							TimeInForce: types.TimeInForceGTC,
							GroupID:     s.groupID,
						},
					)

					makerQuota.Commit()
					hedgeQuota.Commit()
					bidExposureInUsd = bidExposureInUsd.Add(requiredQuote)
				} else {
					makerQuota.Rollback()
					hedgeQuota.Rollback()
				}
			}
		}
		if !disableMakerAsk {
			for i := 0; i < s.NumLayers; i++ {
				askPrice := askPriceSpread(i, bestAskPrice)
				if askPrice.IsZero() {
					s.logger.Warnf("no valid ask price, skip quoting")
					break
				}

				quotePrice := fixedpoint.Zero
				if s.UseQuoteQuantity {
					quotePrice = askPrice
				}
				askQuantity, err := s.getInitialLayerQuantity(i, quotePrice)
				if err != nil {
					return err
				}

				// apply D2 size scale
				if sizeScale < 1.0 {
					askQuantity = askQuantity.Mul(fixedpoint.NewFromFloat(sizeScale))
				}

				if i == 0 {
					s.logger.Infof("maker best ask price %f", askPrice.Float64())
					makerBestAskPriceMetrics.With(s.metricsLabels).Set(askPrice.Float64())
				}

				requiredBase := s.makerMarket.TruncateQuantity(askQuantity)

				if requiredBase.Compare(makerQuota.BaseAsset.Available) > 0 {
					s.logger.Infof("%s maker base balance %s is not enough for ask layer %d (required %s), skip remaining ask layers",
						s.Symbol, makerQuota.BaseAsset.Available.String(), i, requiredBase.String())
					break
				}

				askQuantity = requiredBase

				if s.makerMarket.IsDustQuantity(askQuantity, askPrice) {
					continue
				}

				if makerQuota.BaseAsset.Lock(requiredBase) &&
					(s.DryRun || (s.hedgeSession.Margin || hedgeQuota.QuoteAsset.Lock(requiredBase.Mul(askPrice)))) {

					// if we sell on the maker market, then we need to buy the base from the hedge session
					submitOrders = append(
						submitOrders, types.SubmitOrder{
							Symbol:      s.Symbol,
							Market:      s.makerMarket,
							Type:        orderType,
							Side:        types.SideTypeSell,
							Price:       askPrice,
							Quantity:    askQuantity,
							TimeInForce: types.TimeInForceGTC,
							GroupID:     s.groupID,
						},
					)
					makerQuota.Commit()
					hedgeQuota.Commit()

					askExposureInUsd = askExposureInUsd.Add(requiredBase.Mul(askPrice))
				} else {
					makerQuota.Rollback()
					hedgeQuota.Rollback()
				}

			}
		}
	} else {
		if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
			disableMakerBid, disableMakerAsk = s.syntheticHedgeBorrowableCheck(disableMakerBid, disableMakerAsk)
		} else {
			disableMakerBid, disableMakerAsk = s.simpleHedgeBorrowableCheck(disableMakerBid, disableMakerAsk)
		}

		// default maker order generation
		s.logger.Infof("%s source book ticker: ask/bid = %s/%s (%s)", s.Symbol, bestAskPrice.String(), bestBidPrice.String(), calculateSpread(bestAskPrice, bestBidPrice).Percentage())
		if !disableMakerBid {
			for i := 0; i < s.NumLayers; i++ {
				bidPrice := fixedpoint.Zero
				if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
					// note: the accumulativeBidQuantity is not used yet,
					// reason: the fiat market base unit is different from the maker market.
					if bid, _, ok := s.SyntheticHedge.GetQuotePrices(); ok {
						bidPrice = bid
					} else {
						s.logger.Warnf("no valid synthetic price")
					}
				} else {
					bidPrice = bidPricer(i, bestBidPrice)
				}

				if bidPrice.IsZero() {
					s.logger.Warnf("no valid bid price, skip quoting")
					break
				}

				quotePrice := fixedpoint.Zero
				if s.UseQuoteQuantity {
					quotePrice = bidPrice
				}

				bidQuantity, err := s.getInitialLayerQuantity(i, quotePrice)
				if err != nil {
					return err
				}

				// apply D2 size scale
				if sizeScale < 1.0 {
					bidQuantity = bidQuantity.Mul(fixedpoint.NewFromFloat(sizeScale))
				}

				// for maker bid orders
				coverQuantity := bidQuantity
				if s.UseQuoteQuantity {
					coverQuantity = bidQuantity.Mul(bidPrice)
				}
				coverBidDepth(coverQuantity)

				if i == 0 {
					s.logger.Infof("maker best bid price %f", bidPrice.Float64())
					makerBestBidPriceMetrics.With(s.metricsLabels).Set(bidPrice.Float64())
				}

				requiredQuote := s.makerMarket.TruncateQuoteQuantity(bidQuantity.Mul(bidPrice))

				if requiredQuote.Compare(makerQuota.QuoteAsset.Available) > 0 {
					s.logger.Infof("%s maker quote balance %s is not enough for bid layer %d (required %s), skip remaining bid layers",
						s.Symbol, makerQuota.QuoteAsset.Available.String(), i, requiredQuote.String())
					break
				}

				bidQuantity = s.makerMarket.TruncateQuantity(requiredQuote.Div(bidPrice))

				if s.makerMarket.IsDustQuantity(bidQuantity, bidPrice) {
					continue
				}

				// if we bought, then we need to sell the base from the hedge session
				// if the hedge session is a margin session, we don't need to lock the base asset
				if makerQuota.QuoteAsset.Lock(requiredQuote) &&
					(s.DryRun || (s.hedgeSession.Margin || hedgeQuota.BaseAsset.Lock(bidQuantity))) {

					// if we bought, then we need to sell the base from the hedge session
					submitOrders = append(
						submitOrders, types.SubmitOrder{
							Symbol:      s.Symbol,
							Market:      s.makerMarket,
							Type:        orderType,
							Side:        types.SideTypeBuy,
							Price:       bidPrice,
							Quantity:    bidQuantity,
							TimeInForce: types.TimeInForceGTC,
							GroupID:     s.groupID,
						},
					)

					makerQuota.Commit()
					hedgeQuota.Commit()
					bidExposureInUsd = bidExposureInUsd.Add(requiredQuote)
				} else {
					makerQuota.Rollback()
					hedgeQuota.Rollback()
				}

			}
		}

		// for maker ask orders
		if !disableMakerAsk {
			for i := 0; i < s.NumLayers; i++ {
				askPrice := fixedpoint.Zero
				if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
					if _, ask, ok := s.SyntheticHedge.GetQuotePrices(); ok {
						askPrice = ask
					} else {
						s.logger.Warnf("no valid synthetic price")
					}
				} else {
					askPrice = askPricer(i, bestAskPrice)
				}

				if askPrice.IsZero() {
					s.logger.Warnf("no valid ask price, skip quoting")
					break
				}

				quotePrice := fixedpoint.Zero
				if s.UseQuoteQuantity {
					quotePrice = askPrice
				}
				askQuantity, err := s.getInitialLayerQuantity(i, quotePrice)
				if err != nil {
					return err
				}

				// apply D2 size scale
				if sizeScale < 1.0 {
					askQuantity = askQuantity.Mul(fixedpoint.NewFromFloat(sizeScale))
				}

				coverQuantity := askQuantity
				if s.UseQuoteQuantity {
					coverQuantity = askQuantity.Mul(askPrice)
				}
				coverAskDepth(coverQuantity)

				if i == 0 {
					s.logger.Infof("maker best ask price %f", askPrice.Float64())
					makerBestAskPriceMetrics.With(s.metricsLabels).Set(askPrice.Float64())
				}

				requiredBase := s.makerMarket.TruncateQuantity(askQuantity)

				if requiredBase.Compare(makerQuota.BaseAsset.Available) > 0 {
					s.logger.Infof("%s maker base balance %s is not enough for ask layer %d (required %s), skip remaining ask layers",
						s.Symbol, makerQuota.BaseAsset.Available.String(), i, requiredBase.String())
					break
				}

				askQuantity = requiredBase

				if s.makerMarket.IsDustQuantity(askQuantity, askPrice) {
					continue
				}

				if makerQuota.BaseAsset.Lock(requiredBase) &&
					(s.DryRun || (s.hedgeSession.Margin || hedgeQuota.QuoteAsset.Lock(requiredBase.Mul(askPrice)))) {

					// if we bought, then we need to sell the base from the hedge session
					submitOrders = append(
						submitOrders, types.SubmitOrder{
							Symbol:      s.Symbol,
							Market:      s.makerMarket,
							Type:        orderType,
							Side:        types.SideTypeSell,
							Price:       askPrice,
							Quantity:    askQuantity,
							TimeInForce: types.TimeInForceGTC,
							GroupID:     s.groupID,
						},
					)
					makerQuota.Commit()
					hedgeQuota.Commit()

					askExposureInUsd = askExposureInUsd.Add(requiredBase.Mul(askPrice))
				} else {
					makerQuota.Rollback()
					hedgeQuota.Rollback()
				}

				if s.QuantityMultiplier.Sign() > 0 {
					askQuantity = askQuantity.Mul(s.QuantityMultiplier)
				}
			}
		}
	}

	if len(submitOrders) == 0 {
		s.logger.Warnf("no orders generated")
		return nil
	}

	if s.DryRun {
		var buyOrders, sellOrders []types.SubmitOrder
		for _, order := range submitOrders {
			if order.Side == types.SideTypeBuy {
				buyOrders = append(buyOrders, order)
			} else {
				sellOrders = append(sellOrders, order)
			}
		}
		s.logger.Info("[dryRun] maker buy orders:")
		for i, order := range buyOrders {
			s.logger.Infof("[dryRun] %d: price=%f, quantity=%f, quote quantity=%s", i, order.Price.Float64(), order.Quantity.Float64(), order.Quantity.Mul(order.Price))
		}
		s.logger.Info("[dryRun] maker sell orders:")
		for i, order := range sellOrders {
			s.logger.Infof("[dryRun] %d: price=%f, quantity=%f, quote quantity=%s", i, order.Price.Float64(), order.Quantity.Float64(), order.Quantity.Mul(order.Price))
		}
		return nil
	}

	formattedOrders, err := s.makerSession.FormatOrders(submitOrders)
	if err != nil {
		return err
	}

	defer s.tradeCollector.Process()

	makerOrderPlacementProfile := timeprofile.Start("makerOrderPlacement")

	sendAt := time.Now()

	// we don't retry here, so errIdx is not used, if the order placement fails, we just skip this round
	createdOrders, _, err := bbgo.BatchPlaceOrder(
		ctx, s.makerSession.Exchange, func(createdOrder types.Order) {
			s.makerOrderCreateCallback(createdOrder)
			s.orderTimingTracker.RecordOrder(createdOrder, sendAt)
		}, formattedOrders...,
	)

	if err != nil {
		if raiseWarningLevelLimiter.Allow() {
			s.logger.WithError(err).Warnf("unable to place maker orders, will retry in the next round: %+v", formattedOrders)
		} else {
			s.logger.WithError(err).Errorf("unable to place maker orders, error persists (rate %f): %+v", raiseWarningLevelLimiter.Limit(), formattedOrders)
		}

		var recoverErr *types.RecoverOrderError
		if errors.As(err, &recoverErr) {
			if !recoverErr.IsNotFound() {
				recoverErr.Debug(true)
			}
		}

		return err
	}

	s.makerOrderPlacementDurationMetrics.Observe(float64(makerOrderPlacementProfile.Stop().Milliseconds()))
	s.openOrderBidExposureInUsdMetrics.Set(bidExposureInUsd.Float64())
	s.openOrderAskExposureInUsdMetrics.Set(askExposureInUsd.Float64())

	_ = createdOrders
	return nil
}

func (s *Strategy) makerOrderCreateCallback(createdOrder types.Order) {
	s.orderStore.Add(createdOrder)
	s.activeMakerOrders.Add(createdOrder)
}

// tryArbitrage tries to arbitrage between the source and maker exchange
func (s *Strategy) tryArbitrage(ctx context.Context, quote *Quote, disableBid, disableAsk bool) (bool, error) {
	if s.makerBook == nil {
		return false, nil
	}

	marginBidPrice := quote.BestBidPrice.Mul(fixedpoint.One.Sub(quote.BidMargin))
	marginAskPrice := quote.BestAskPrice.Mul(fixedpoint.One.Add(quote.AskMargin))

	makerBid, makerAsk, ok := s.makerBook.BestBidAndAsk()
	if !ok {
		return false, nil
	}

	makerAccount := s.makerSession.GetAccount()
	hedgeAccount := s.hedgeSession.GetAccount()

	var iocOrders []types.SubmitOrder
	if makerAsk.Price.Compare(marginBidPrice) <= 0 {
		quoteBalance, hasQuote := makerAccount.Balance(s.makerMarket.QuoteCurrency)
		if !hasQuote || disableBid {
			return false, nil
		}

		availableQuote := s.makerMarket.TruncateQuoteQuantity(quoteBalance.Available)

		askPvs := s.makerBook.SideBook(types.SideTypeSell)
		sumPv := aggregatePriceVolumeSliceWithPriceFilter(types.SideTypeSell, askPvs, marginBidPrice)
		qty := fixedpoint.Min(availableQuote.Div(sumPv.Price), sumPv.Volume)

		if sourceBase, ok := hedgeAccount.Balance(s.hedgeMarket.BaseCurrency); ok {
			qty = fixedpoint.Min(qty, sourceBase.Available)
		} else {
			// insufficient hedge base balance for arbitrage
			return false, nil
		}

		if s.makerMarket.IsDustQuantity(qty, sumPv.Price) {
			return false, nil
		}

		iocOrders = append(
			iocOrders, types.SubmitOrder{
				Symbol:      s.Symbol,
				Market:      s.makerMarket,
				Type:        types.OrderTypeLimit,
				Side:        types.SideTypeBuy,
				Price:       sumPv.Price,
				Quantity:    qty,
				TimeInForce: types.TimeInForceIOC,
			},
		)

	} else if makerBid.Price.Compare(marginAskPrice) >= 0 {
		baseBalance, hasBase := makerAccount.Balance(s.makerMarket.BaseCurrency)
		if !hasBase || disableAsk {
			return false, nil
		}

		availableBase := s.makerMarket.TruncateQuantity(baseBalance.Available)

		bidPvs := s.makerBook.SideBook(types.SideTypeBuy)
		sumPv := aggregatePriceVolumeSliceWithPriceFilter(types.SideTypeBuy, bidPvs, marginAskPrice)
		qty := fixedpoint.Min(availableBase, sumPv.Volume)

		if sourceQuote, ok := hedgeAccount.Balance(s.hedgeMarket.QuoteCurrency); ok {
			qty = fixedpoint.Min(qty, quote.BestAskPrice.Div(sourceQuote.Available))
		} else {
			// insufficient hedge quote balance for arbitrage
			return false, nil
		}

		if s.makerMarket.IsDustQuantity(qty, sumPv.Price) {
			return false, nil
		}

		// send ioc order for arbitrage
		iocOrders = append(
			iocOrders, types.SubmitOrder{
				Symbol:      s.Symbol,
				Market:      s.makerMarket,
				Type:        types.OrderTypeLimit,
				Side:        types.SideTypeSell,
				Price:       sumPv.Price,
				Quantity:    qty,
				TimeInForce: types.TimeInForceIOC,
			},
		)
	}

	if len(iocOrders) == 0 {
		return false, nil
	}

	if s.DryRun {
		s.logger.Infof("[dryRun] arbitrage IOC orders: %+v", iocOrders)
		return false, nil
	}

	// send ioc order for arbitrage
	formattedOrders, err := s.makerSession.FormatOrders(iocOrders)
	if err != nil {
		return false, err
	}

	defer s.tradeCollector.Process()

	createdOrders, _, err := bbgo.BatchPlaceOrder(
		ctx,
		s.makerSession.Exchange,
		s.makerOrderCreateCallback,
		formattedOrders...,
	)

	if err != nil {
		return len(createdOrders) > 0, err
	}

	s.logger.Infof("sent arbitrage IOC order: %+v", createdOrders)
	return true, nil
}

func AdjustHedgeQuantityWithAvailableBalance(
	account *types.Account,
	market types.Market,
	side types.SideType, quantity, lastPrice fixedpoint.Value,
) fixedpoint.Value {
	switch side {

	case types.SideTypeBuy:
		if quote, ok := account.Balance(market.QuoteCurrency); ok {
			if quote.Available.Compare(market.MinNotional) < 0 {
				return fixedpoint.Zero
			}

			availableQuote := market.TruncateQuoteQuantity(quote.Available)
			quantity = bbgo.AdjustQuantityByMaxAmount(quantity, lastPrice, availableQuote)
		}

	case types.SideTypeSell:
		if base, ok := account.Balance(market.BaseCurrency); ok {
			quantity = fixedpoint.Min(quantity, base.Available)
		}
	}

	// truncate the quantity to the supported precision
	return market.TruncateQuantity(quantity)
}

// canDelayHedge returns true if the hedge can be delayed
func (s *Strategy) canDelayHedge(hedgeSide types.SideType, pos fixedpoint.Value) bool {
	if s.DelayedHedge == nil || !s.DelayedHedge.Enabled {
		return false
	}

	sig := s.lastAggregatedSignal.Get()
	signalAbs := math.Abs(sig)
	if signalAbs < s.DelayedHedge.SignalThreshold {
		return false
	}

	// if the signal is strong enough, we can delay the hedge and wait for the next tick
	period, ok := s.getPositionHoldingPeriod(time.Now())
	if !ok {
		return false
	}

	var maxDelay = s.DelayedHedge.MaxDelayDuration.Duration()
	var delay = s.DelayedHedge.FixedDelayDuration.Duration()

	if s.DelayedHedge.DynamicDelayScale != nil {
		if scale, _ := s.DelayedHedge.DynamicDelayScale.Scale(); scale != nil {
			delay = time.Duration(scale.Call(signalAbs)) * time.Millisecond
		}
	}

	if delay > maxDelay {
		delay = maxDelay
	}

	if (sig > 0 && hedgeSide == types.SideTypeSell) || (sig < 0 && hedgeSide == types.SideTypeBuy) {
		if period < delay {
			s.logger.Infof(
				"delay hedge enabled, signal %f is strong enough, waiting for the next tick to hedge %s quantity (max delay %s)",
				sig, pos, delay,
			)

			delayedHedgeCounterMetrics.With(s.metricsLabels).Inc()
			delayedHedgeMaxDurationMetrics.With(s.metricsLabels).Observe(float64(delay.Milliseconds()))
			return true
		}
	}

	return false
}

func (s *Strategy) cancelSpreadMakerOrderAndReturnCoveredPos(
	ctx context.Context,
) fixedpoint.Value {
	s.logger.Infof("canceling current spread maker order...")

	finalOrder, err := s.SpreadMaker.cancelAndQueryOrder(ctx)
	if err != nil {
		s.logger.WithError(err).Errorf("spreadMaker: cancel order error")
		return fixedpoint.Zero
	}

	// if the final order is nil means the order is already canceled or not found
	if finalOrder == nil {
		return fixedpoint.Zero
	}

	spreadMakerVolumeMetrics.With(s.metricsLabels).Add(finalOrder.ExecutedQuantity.Float64())
	spreadMakerQuoteVolumeMetrics.With(s.metricsLabels).Add(finalOrder.ExecutedQuantity.Mul(finalOrder.Price).Float64())

	remainingQuantity := finalOrder.GetRemainingQuantity()
	reduceCover := remainingQuantity

	// for sell orders, we need to return the negative quantity to the covered position
	if finalOrder.Side == types.SideTypeSell {
		reduceCover = remainingQuantity.Neg()
	}

	s.logger.Infof("returning remaining quantity %f to the covered position", remainingQuantity.Float64())
	s.positionExposure.Cover(reduceCover)
	return reduceCover
}

func (s *Strategy) spreadMakerHedge(ctx context.Context, sig float64) error {
	now := time.Now()
	uncoveredPosition := s.positionExposure.GetUncovered()
	hedgeDelta := uncoveredToDelta(uncoveredPosition)

	if s.SpreadMaker == nil || !s.SpreadMaker.Enabled || s.makerBook == nil {
		return nil
	}

	makerBid, makerAsk, hasMakerPrice := s.makerBook.BestBidAndAsk()
	if !hasMakerPrice {
		return nil
	}

	curOrder, hasOrder := s.SpreadMaker.getOrder()

	if makerOrderForm, ok := s.SpreadMaker.canSpreadMaking(
		sig, s.Position, uncoveredPosition, hedgeDelta, s.makerMarket, makerBid.Price, makerAsk.Price,
	); ok {
		s.logger.Infof(
			"spreadMaker: position %f@%f, maker book bid %f/%f order form: %+v",
			s.Position.GetBase().Float64(),
			s.Position.GetAverageCost().Float64(),
			makerAsk.Price.Float64(),
			makerBid.Price.Float64(),
			makerOrderForm,
		)

		// if we have the existing order, cancel it and return the covered position
		// keptOrder means we kept the current order and we don't need to place a new order
		keptOrder := false
		if hasOrder {
			keptOrder = s.SpreadMaker.shouldKeepOrder(curOrder, now)
			if !keptOrder {
				s.logger.Infof("spreadMaker: canceling current spread maker order...")
				s.cancelSpreadMakerOrderAndReturnCoveredPos(ctx)
			}
		}

		if !hasOrder || !keptOrder {
			if s.DryRun {
				s.logger.Infof("[dryRun] spread maker order: %+v", makerOrderForm)
				return nil
			}

			spreadMakerCounterMetrics.With(s.metricsLabels).Inc()
			s.logger.Infof("spreadMaker: placing new spread maker order: %+v...", makerOrderForm)

			coverDelta := quantityToDelta(makerOrderForm.Quantity, makerOrderForm.Side).Neg()
			s.positionExposure.Cover(coverDelta)

			retOrder, err := s.SpreadMaker.placeOrder(ctx, makerOrderForm)
			if err != nil {
				s.positionExposure.Uncover(coverDelta)

				s.logger.WithError(err).
					WithFields(makerOrderForm.LogFields()).
					Errorf("spreadMaker: unable to place spread maker order: %+v", makerOrderForm)

			} else if retOrder != nil {
				s.orderStore.Add(*retOrder)
				s.orderStore.Prune(8 * time.Hour)
				s.logger.Infof(
					"spreadMaker: order placed: #%d %f@%f (%s)", retOrder.OrderID, retOrder.Quantity.Float64(),
					retOrder.Price.Float64(), retOrder.Status,
				)
			}
		}
	} else if hasOrder {
		// cancel existing spread maker order if the signal is not strong enough
		if s.SpreadMaker.ReverseSignalOrderCancel {
			if !isSignalSidePosition(sig, s.Position.Side()) {
				s.logger.Infof("spreadMaker: canceling current spread maker order due to reversed signal...")
				s.cancelSpreadMakerOrderAndReturnCoveredPos(ctx)
			}
		} else {
			shouldKeep := s.SpreadMaker.shouldKeepOrder(curOrder, now)
			if !shouldKeep {
				s.logger.Infof("spreadMaker: canceling current spread maker order due to expiry time...")
				s.cancelSpreadMakerOrderAndReturnCoveredPos(ctx)
			}
		}
	}

	return nil
}

// hedge is the main hedge dispatching function that will be executed periodically
func (s *Strategy) hedge(ctx context.Context) {
	uncoveredPosition := s.positionExposure.GetUncovered()
	if uncoveredPosition.IsZero() && s.positionExposure.IsClosed() {
		s.logger.Warnf("no uncovered position and no exposure, skip hedging")
		return
	}

	s.logger.Infof("hedging uncovered position %s (%s)",
		uncoveredPosition.String(), s.positionExposure.String(),
	)

	sig := s.lastSmoothedAggregatedSignal.Get()
	if s.SpreadMaker != nil && s.SpreadMaker.Enabled {
		if err := s.spreadMakerHedge(ctx, sig); err != nil {
			s.logger.WithError(err).Errorf("spreadMaker: unable to place spread maker order")
		}
	}

	// Retrieve the uncovered position again after spread maker.
	// The returned trades could have already closed the position,
	// Spread maker could have also placed a new order and increase the covered position.
	// This ensures that we hedge the correct uncovered position.
	uncoveredPosition = s.positionExposure.GetUncovered()
	if uncoveredPosition.IsZero() {
		s.logger.Warnf("no uncoverd position after spread maker, skip hedging")
		return
	}

	// hedgeDelta is the reverse of the uncovered position
	//
	// if the uncovered position is a positive number, e.g., +10 BTC,
	// then we need to sell 10 BTC, that's -10 BTC, hence call .Neg() here
	// if the uncovered position is a negative number, e.g., -10 BTC,
	// then we need to buy 10 BTC, that's +10 BTC, hence call .Neg() here
	hedgeDelta := uncoveredToDelta(uncoveredPosition)

	// side is the order side
	side := deltaToSide(hedgeDelta)
	qty := hedgeDelta.Abs()

	// check dust quantity
	lastPrice := s.lastPrice.Get()
	if lastPrice.IsZero() {
		s.logger.Warnf("last price is zero, hedge quantity is %s", qty.String())
	}

	if lastPrice.Sign() > 0 && s.hedgeMarket.IsDustQuantity(qty, lastPrice) {
		s.logger.Debugf("hedge quantity %s is dust, skip hedging", qty.String())
		return
	}

	if s.canDelayHedge(side, hedgeDelta) {
		return
	}

	// dispatch the uncovered position to the hedging methods
	// this prevents duplicated uncovered position in the future rounds.
	// the uncovered position will be recovered if the hedging fails.
	//
	// if we don't do this, the uncovered position will be duplicated
	// if the hedging fails and we will keep trying to hedge the same position
	// in the next round, which is not what we want.
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		if err := s.SplitHedge.Hedge(ctx, uncoveredPosition, hedgeDelta); err != nil {
			s.logger.WithError(err).Errorf("unable to hedge via split hedge")
			return
		}
	} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		if err := s.SyntheticHedge.Hedge(ctx, uncoveredPosition, hedgeDelta); err != nil {
			s.logger.WithError(err).Errorf("unable to place synthetic hedge order")
			return
		}
	} else {
		if _, err := s.directHedge(ctx, uncoveredPosition, hedgeDelta); err != nil {
			s.logger.WithError(err).Errorf("unable to hedge position %s %s %f", s.Symbol, side.String(), hedgeDelta.Float64())
			return
		}
	}

	// if we reach here, means the hedge is successful,
	// reset the position start time for the holding period
	s.resetPositionStartTime()
}

func (s *Strategy) directHedge(
	ctx context.Context, uncoveredPosition, hedgeDelta fixedpoint.Value,
) (*types.Order, error) {
	if s.hedgeSession.IsInMaintenance() {
		return nil, fmt.Errorf("hedge session %s is in maintenance, skip direct hedge", s.hedgeSession.Name)
	}

	if s.hedgeSession.Connectivity != nil && !s.hedgeSession.Connectivity.IsConnected() {
		return nil, fmt.Errorf("hedge session %s is disconnected, skip direct hedge", s.hedgeSession.Name)
	}

	quantity := hedgeDelta.Abs()
	side := deltaToSide(hedgeDelta)
	price := s.lastPrice.Get()

	bestBid, bestAsk, ok := s.sourceBook.BestBidAndAsk()
	if ok {
		switch side {
		case types.SideTypeBuy:
			price = bestAsk.Price
		case types.SideTypeSell:
			price = bestBid.Price
		}
	}

	account := s.hedgeSession.GetAccount()
	if s.hedgeSession.Margin {
		// check the margin level
		if !s.MinMarginLevel.IsZero() && !account.MarginLevel.IsZero() && account.MarginLevel.Compare(s.MinMarginLevel) < 0 {
			err := fmt.Errorf("margin level is too low, current margin level: %f, required margin level: %f",
				account.MarginLevel.Float64(), s.MinMarginLevel.Float64(),
			)
			return nil, err
		}
	} else {
		quantity = AdjustHedgeQuantityWithAvailableBalance(
			account, s.hedgeMarket, side, quantity, price,
		)
	}

	if s.MaxHedgeQuoteQuantityPerOrder.Sign() > 0 && !price.IsZero() {
		quantity = s.hedgeMarket.AdjustQuantityByMaxAmount(quantity, price, s.MaxHedgeQuoteQuantityPerOrder)
	} else {
		// truncate quantity for the supported precision
		quantity = s.hedgeMarket.TruncateQuantity(quantity)
	}

	if s.hedgeMarket.IsDustQuantity(quantity, price) {
		s.logger.Infof("skip dust quantity: %s @ price %f", quantity.String(), price.Float64())
		return nil, nil
	}

	if s.hedgeErrorRateReservation != nil {
		if !s.hedgeErrorRateReservation.OK() {
			return nil, nil
		}

		bbgo.Notify("Hit hedge error rate limit, waiting...")
		time.Sleep(s.hedgeErrorRateReservation.Delay())
		s.hedgeErrorRateReservation = nil
	}

	if s.DryRun {
		s.logger.Infof("[dryRun] hedge order: %s %s @ %s", side.String(), quantity.String(), price.String())
		return nil, nil
	}

	bbgo.Notify("Submitting %s hedge order %s %v", s.Symbol, side.String(), quantity)

	submitOrders := []types.SubmitOrder{
		{
			Market:           s.hedgeMarket,
			Symbol:           s.Symbol,
			Type:             types.OrderTypeMarket,
			Side:             side,
			Quantity:         quantity,
			MarginSideEffect: types.SideEffectTypeMarginBuy,
		},
	}

	formattedOrders, err := s.hedgeSession.FormatOrders(submitOrders)
	if err != nil {
		return nil, fmt.Errorf("unable to format hedge orders: %w", err)
	}

	orderCreateCallback := func(createdOrder types.Order) {
		s.orderStore.Add(createdOrder)
	}

	defer s.tradeCollector.Process()

	coverDelta := quantityToDelta(quantity, side).Neg()
	s.positionExposure.Cover(coverDelta)

	createdOrders, _, err := bbgo.BatchPlaceOrder(
		ctx, s.hedgeSession.Exchange, orderCreateCallback, formattedOrders...,
	)

	if err != nil {
		s.hedgeErrorRateReservation = s.hedgeErrorLimiter.Reserve()
		s.positionExposure.Uncover(coverDelta)
		return nil, fmt.Errorf("unable to place order: %w", err)
	}

	if len(createdOrders) == 0 {
		s.positionExposure.Uncover(coverDelta)
		return nil, fmt.Errorf("no hedge orders created")
	}

	createdOrder := createdOrders[0]

	s.logger.Infof("submitted hedge orders: %+v", createdOrder)
	return &createdOrder, nil
}

func (s *Strategy) tradeRecover(ctx context.Context) {
	defer s.logger.Info("trade recover worker exited")

	s.wg.Add(1)
	defer s.wg.Done()

	tradeScanInterval := s.RecoverTradeScanPeriod.Duration()
	if tradeScanInterval == 0 {
		tradeScanInterval = 30 * time.Minute
	}

	tradeScanOverlapBufferPeriod := 5 * time.Minute

	tradeScanTicker := time.NewTicker(tradeScanInterval)
	defer tradeScanTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-tradeScanTicker.C:
			s.logger.Infof("scanning trades from %s ago...", tradeScanInterval)

			if s.RecoverTrade {
				startTime := time.Now().Add(-tradeScanInterval).Add(-tradeScanOverlapBufferPeriod)

				// if source symbol is set, and no split hedge or synthetic hedge is configured,
				// recover trades only when in simple hedge mode
				if s.simpleHedgeMode {
					if err := s.tradeCollector.Recover(
						ctx, s.hedgeSession.Exchange.(types.ExchangeTradeHistoryService), s.SourceSymbol, startTime,
					); err != nil {
						s.logger.WithError(err).Errorf("query trades error")
					}
				}

				// always recover trades for the maker session if symbol is set
				if s.Symbol != "" {
					if err := s.tradeCollector.Recover(
						ctx, s.makerSession.Exchange.(types.ExchangeTradeHistoryService), s.Symbol, startTime,
					); err != nil {
						s.logger.WithError(err).Errorf("query trades error")
					}
				}
			}
		}
	}
}

func (s *Strategy) Defaults() error {
	if s.BollBandInterval == "" {
		s.BollBandInterval = types.Interval1m
	}

	if s.MaxDelayHedgeDuration == 0 {
		s.MaxDelayHedgeDuration = types.Duration(10 * time.Second)
	}

	if s.DelayHedgeSignalThreshold == 0.0 {
		s.DelayHedgeSignalThreshold = 0.5
	}

	if s.SourceDepthLevel == "" {
		s.SourceDepthLevel = types.DepthLevelMedium
	}

	if s.BollBandMarginFactor.IsZero() {
		s.BollBandMarginFactor = fixedpoint.One
	}

	if s.BollBandMargin.IsZero() {
		s.BollBandMargin = fixedpoint.NewFromFloat(0.001)
	}

	// configure default values
	if s.UpdateInterval == 0 {
		s.UpdateInterval = types.Duration(time.Second)
	}

	if s.AdaptiveQuoteInterval != nil && s.AdaptiveQuoteInterval.Enabled {
		if err := s.AdaptiveQuoteInterval.Defaults(); err != nil {
			return err
		}
	}

	if s.SourceBookUpdateMonitor != nil && s.SourceBookUpdateMonitor.Enabled {
		if err := s.SourceBookUpdateMonitor.Defaults(); err != nil {
			return err
		}
	}

	if s.HedgeInterval == 0 {
		s.HedgeInterval = types.Duration(10 * time.Second)
	}

	if s.AggregatedSignal == nil {
		s.AggregatedSignal = &AggregatedSignalConfig{
			SmoothingWindow: 0,
			SmoothingType:   indicatorv2.SmoothingTypeEMA,
		}
	}

	if s.NumLayers == 0 {
		s.NumLayers = 1
	}

	if s.MinMarginLevel.IsZero() {
		s.MinMarginLevel = fixedpoint.NewFromFloat(3.0)
	}

	if s.MaxHedgeAccountLeverage.IsZero() {
		s.MaxHedgeAccountLeverage = fixedpoint.NewFromFloat(1.2)
	}

	if s.BidMargin.IsZero() {
		if !s.Margin.IsZero() {
			s.BidMargin = s.Margin
		} else {
			s.BidMargin = defaultMargin
		}
	}

	if s.AskMargin.IsZero() {
		if !s.Margin.IsZero() {
			s.AskMargin = s.Margin
		} else {
			s.AskMargin = defaultMargin
		}
	}

	if s.CircuitBreaker == nil {
		s.CircuitBreaker = circuitbreaker.NewBasicCircuitBreaker(ID, s.InstanceID(), s.Symbol)
	} else {
		s.CircuitBreaker.SetMetricsInfo(ID, s.InstanceID(), s.Symbol)
	}

	if s.EnableSignalMargin {
		if s.SignalReverseSideMargin.Scale == nil {
			s.SignalReverseSideMargin.Scale = &bbgo.SlideRule{
				ExpScale: &bbgo.ExponentialScale{
					Domain: [2]float64{0, 2.0},
					Range:  [2]float64{0.00010, 0.00500},
				},
				QuadraticScale: nil,
			}
		}

		if s.SignalTrendSideMarginDiscount.Scale == nil {
			s.SignalTrendSideMarginDiscount.Scale = &bbgo.SlideRule{
				ExpScale: &bbgo.ExponentialScale{
					Domain: [2]float64{0, 2.0},
					Range:  [2]float64{0.00010, 0.00500},
				},
			}
		}

		if s.SignalTrendSideMarginDiscount.Threshold == 0.0 {
			s.SignalTrendSideMarginDiscount.Threshold = 1.0
		}
	}

	if s.DelayedHedge != nil {
		// default value protection for delayed hedge
		if s.DelayedHedge.MaxDelayDuration == 0 {
			s.DelayedHedge.MaxDelayDuration = types.Duration(3 * time.Second)
		}

		if s.DelayedHedge.SignalThreshold == 0.0 {
			s.DelayedHedge.SignalThreshold = 0.5
		}
	}

	if s.MinMarginLevel.IsZero() {
		s.MinMarginLevel = fixedpoint.NewFromFloat(2.0)
	}

	if s.ProfitReport != nil {
		s.ProfitReport.Defaults()
	}

	// circuitBreakerAlertLimiter is for CircuitBreaker alerts
	s.circuitBreakerAlertLimiter = rate.NewLimiter(rate.Every(3*time.Minute), 2)
	s.reportProfitStatsRateLimiter = rate.NewLimiter(rate.Every(3*time.Minute), 1)
	s.hedgeErrorLimiter = rate.NewLimiter(rate.Every(1*time.Minute), 1)
	s.cooldownLogLimiter = rate.NewLimiter(rate.Every(10*time.Minute), 1)

	// Set SourceSymbol to Symbol if not set
	if s.SourceSymbol == "" {
		s.SourceSymbol = s.Symbol
	}

	if s.MakerSymbol == "" {
		s.MakerSymbol = s.Symbol
	}

	if s.HedgeSession == "" {
		s.HedgeSession = s.SourceExchange
	}

	if s.MakerSession == "" {
		s.MakerSession = s.MakerExchange
	}

	if s.SignalSource == "" {
		s.SignalSource = s.HedgeSession
	}

	if s.EnableDirectionDivergence {
		if s.DivergenceTau == 0 {
			s.DivergenceTau = 0.2
		}
		if s.DivergenceEpsM == 0 {
			s.DivergenceEpsM = 0.05
		}
		if s.DivergenceMarginK == 0 {
			s.DivergenceMarginK = 1.5
		}
		if s.DivergenceSizeK == 0 {
			s.DivergenceSizeK = 0.8
		}
		if s.DivergenceDisableThreshold == 0 {
			s.DivergenceDisableThreshold = 0.6
		}
	}

	if s.AuthTimeout.Duration() == 0 {
		s.AuthTimeout = types.Duration(3 * time.Minute)
	}

	return nil
}

func (s *Strategy) Validate() error {
	if s.Quantity.IsZero() && s.QuantityScale == nil {
		return errors.New("quantity or quantityScale can not be empty")
	}

	if !s.QuantityMultiplier.IsZero() && s.QuantityMultiplier.Sign() < 0 {
		return errors.New("quantityMultiplier can not be a negative number")
	}

	if len(s.Symbol) == 0 {
		return errors.New("symbol is required")
	}

	if s.MakerSession == "" {
		return errors.New("maker session is required")
	}

	if s.HedgeSession == "" {
		return errors.New("hedge session is required")
	}

	if s.AdaptiveQuoteInterval != nil && s.AdaptiveQuoteInterval.Enabled {
		if err := s.AdaptiveQuoteInterval.Validate(); err != nil {
			return err
		}
	}

	if s.SourceBookUpdateMonitor != nil && s.SourceBookUpdateMonitor.Enabled {
		if err := s.SourceBookUpdateMonitor.Validate(); err != nil {
			return err
		}
	}

	if s.ProfitReport != nil {
		if err := s.ProfitReport.Validate(); err != nil {
			return err
		}
	}

	if err := registerInstance(s); err != nil {
		return err
	}

	return nil
}

func (s *Strategy) quoteWorker(ctx context.Context) {
	defer s.logger.Info("quote worker exited")

	s.wg.Add(1)
	defer s.wg.Done()

	defer close(s.quoteWorkerDoneC)

	marketTradeC := make(chan types.Trade)
	fastCancelFn := func(_ context.Context, _ types.Trade) {}
	if s.FastCancel != nil && s.FastCancel.Enabled && s.FastCancel.MarketTradeC != nil {
		marketTradeC = s.FastCancel.MarketTradeC
		fastCancelFn = s.FastCancel.fastCancel
	}

	ticker := time.NewTicker(timejitter.Milliseconds(s.UpdateInterval.Duration(), 200))
	defer ticker.Stop()

	defer func() {
		if s.DryRun {
			return
		}
		recordSendCancelOrders(s.orderTimingTracker, time.Now(), s.activeMakerOrders.Orders()...)
		if err := s.activeMakerOrders.GracefulCancel(ctx, s.makerSession.Exchange); err != nil {
			s.logger.WithError(err).Errorf("can not cancel %s orders", s.Symbol)
		}
	}()

	for {
		select {

		case marketTrade := <-marketTradeC:
			fastCancelFn(ctx, marketTrade)

		case <-s.stopQuoteWorkerC:
			s.logger.Warnf("%s quote worker is exiting due to the stop signal", s.Symbol)
			return

		case <-ctx.Done():
			s.logger.Warnf("%s quote worker is exiting due to the cancelled context", s.Symbol)
			return

		case <-ticker.C:
			if err := s.updateQuote(ctx); err != nil {
				if !errors.Is(err, context.Canceled) {
					s.logger.WithError(err).Errorf("unable to place maker orders")
				}
			}

			// adapt the next quote interval to market volatility (ATR).
			// this only reschedules the ticker; the fast-cancel path above
			// (marketTradeC) is driven by market-trade events and is unaffected.
			if s.AdaptiveQuoteInterval != nil && s.AdaptiveQuoteInterval.Enabled {
				next := s.AdaptiveQuoteInterval.NextInterval(s.UpdateInterval.Duration())
				ticker.Reset(timejitter.Milliseconds(next, 200))
			}

		}
	}
}

func (s *Strategy) accountUpdater(ctx context.Context) {
	defer s.logger.Info("account updater worker exited")

	s.wg.Add(1)
	defer s.wg.Done()

	ticker := time.NewTicker(3 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			s.updateHedgeAccounts(ctx)
		}
	}
}

// updateHedgeAccounts refreshes the account and the prices of every hedge session.
// An error on one session does not stop the others from being updated.
func (s *Strategy) updateHedgeAccounts(ctx context.Context) {
	for _, session := range s.hedgeAccountSessions {
		if _, err := session.UpdateAccount(ctx); err != nil {
			s.logger.WithError(err).Errorf("unable to update account of session %s", session.Name)
		}

		calculator := session.GetAccountValueCalculator()
		if err := calculator.UpdatePrices(ctx); err != nil {
			s.logger.WithError(err).Errorf("unable to update account value with prices of session %s", session.Name)
			continue
		}

		s.logger.Infof("hedge session %s net value ~= %f USD", session.Name, calculator.NetValue().Float64())
	}
}

// collectHedgeAccountSessions returns the main hedge session and every other margin session
// used by the split hedge or synthetic hedge markets, without duplicates.
// The hedge markets must be initialized before calling this.
func (s *Strategy) collectHedgeAccountSessions() []*bbgo.ExchangeSession {
	sessions := []*bbgo.ExchangeSession{s.hedgeSession}
	for _, m := range s.enabledHedgeMarkets() {
		if m.session.Margin && !slices.Contains(sessions, m.session) {
			sessions = append(sessions, m.session)
		}
	}

	return sessions
}

// enabledHedgeMarkets returns the hedge markets of the split hedge or the synthetic hedge
func (s *Strategy) enabledHedgeMarkets() (hedgeMarkets []*HedgeMarket) {
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		for _, m := range s.SplitHedge.hedgeMarketInstances {
			hedgeMarkets = append(hedgeMarkets, m)
		}
	} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		hedgeMarkets = s.SyntheticHedge.sourceMarkets()
		if s.SyntheticHedge.fiatMarket != nil {
			hedgeMarkets = append(hedgeMarkets, s.SyntheticHedge.fiatMarket)
		}
	}

	return hedgeMarkets
}

func (s *Strategy) houseCleanWorker(ctx context.Context) {
	defer s.logger.Info("house clean worker exited")

	s.wg.Add(1)
	defer s.wg.Done()

	expiryDuration := 3 * time.Hour
	ticker := time.NewTicker(15 * time.Minute)

	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			s.orderStore.Prune(expiryDuration)
		}

	}
}

func (s *Strategy) getCoveredPosition() fixedpoint.Value {
	coveredPosition := s.positionExposure.GetPending()
	coveredPositionMetrics.With(s.metricsLabels).Set(coveredPosition.Float64())
	return coveredPosition
}

func (s *Strategy) getUncoveredPosition() fixedpoint.Value {
	return s.positionExposure.GetUncovered()
}

func (s *Strategy) hedgeWorker(ctx context.Context) {
	defer s.logger.Info("hedge worker exited")

	s.wg.Add(1)
	defer s.wg.Done()

	ticker := time.NewTicker(timejitter.Milliseconds(s.HedgeInterval.Duration(), 200))
	defer ticker.Stop()

	reportTicker := time.NewTicker(5 * time.Minute)

	for {
		select {
		case <-ctx.Done():
			return

		case tt := <-ticker.C:
			// For positive position and positive covered position:
			// uncover position = +5 - +3 (covered position) = 2
			//
			// For positive position and negative covered position:
			// uncover position = +5 - (-3) (covered position) = 8
			//
			// meaning we bought 5 on MAX and sent buy order with 3 on binance
			//
			// For negative position:
			// uncover position = -5 - -3 (covered position) = -2
			s.tradeCollector.Process()

			position := s.Position.GetBase()

			if position.IsZero() || s.Position.IsDust() {
				s.resetPositionStartTime()
			} else {
				s.setPositionStartTime(tt)
			}

			if s.DisableHedge {
				continue
			}

			if s.positionExposure.IsClosed() {
				continue
			}

			s.hedge(ctx)

		case <-reportTicker.C:
			if atomic.LoadInt64(&s.profitChanged) > 0 {
				if s.reportProfitStatsRateLimiter.Allow() {
					s.notifyProfitStats()
				}

				atomic.StoreInt64(&s.profitChanged, 0)
			}
		}
	}
}

// splitHedgeSessionNames returns the session names of the split hedge markets,
// from either the split hedge or the split source of the synthetic hedge.
func (s *Strategy) splitHedgeSessionNames() []string {
	var splitHedge *SplitHedge
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		splitHedge = s.SplitHedge
	} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled && s.SyntheticHedge.isSplitSource() {
		splitHedge = s.SyntheticHedge.SplitSource
	}

	if splitHedge == nil {
		return nil
	}

	names := make([]string, 0, len(splitHedge.HedgeMarkets))
	for sessionName := range splitHedge.HedgeMarkets {
		names = append(names, sessionName)
	}

	return names
}

func (s *Strategy) isSimpleHedgeMode() bool {
	return s.SourceSymbol != "" &&
		(s.SplitHedge == nil || !s.SplitHedge.Enabled) &&
		(s.SyntheticHedge == nil || !s.SyntheticHedge.Enabled) &&
		(s.SpreadMaker == nil || !s.SpreadMaker.Enabled)
}

// isHedgeAvailable reports whether the strategy currently has at least one
// usable hedge session/market for its active hedge mode.
func (s *Strategy) isHedgeAvailable() bool {
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		return s.SplitHedge.HasAvailableMarket()
	}
	if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		return s.SyntheticHedge.IsAvailable()
	}
	return !s.hedgeSession.IsInMaintenance() &&
		(s.hedgeSession.Connectivity == nil || s.hedgeSession.Connectivity.IsConnected())
}

func (s *Strategy) CrossRun(
	ctx context.Context, _ bbgo.OrderExecutionRouter, sessions map[string]*bbgo.ExchangeSession,
) error {
	if bbgo.IsBackTesting {
		panic("xmaker strategy does not support backtesting")
	}

	s.tradingCtx, s.cancelTrading = context.WithCancel(ctx)

	instanceID := s.InstanceID()

	configWriter := bytes.NewBuffer(nil)
	s.PrintConfig(configWriter, true, false)
	s.logger.Infof("config: %s", configWriter.String())

	if err := dynamic.InitializeConfigMetrics(ID, instanceID, s); err != nil {
		return err
	}

	// configure sessions
	sourceSession, ok := sessions[s.HedgeSession]
	if !ok {
		return fmt.Errorf("source exchange session %s is not defined", s.HedgeSession)
	}

	s.hedgeSession = sourceSession

	makerSession, ok := sessions[s.MakerExchange]
	if !ok {
		return fmt.Errorf("maker exchange session %s is not defined", s.MakerExchange)
	}

	s.makerSession = makerSession

	// when the hedge session runs in margin (cross) mode, verify the okex
	// account is a loan-enabled margin account before quoting. This is an
	// okex-specific check (see okex.Exchange.EnsureAutoLoanEnabled): a
	// misconfigured account (e.g. a spot account on a cross-margin session)
	// would otherwise reject every hedge order after this instance has
	// already started placing maker orders. On failure only this strategy
	// instance is disabled — bbgo keeps running the rest of the portfolio.
	if s.hedgeSession.Margin {
		if okexExchange, ok := s.hedgeSession.Exchange.(*okex.Exchange); ok {
			if _, err := okexExchange.EnsureAutoLoanEnabled(ctx); err != nil {
				s.logger.WithError(err).Errorf(
					"xmaker: okex hedge account is not a loan-enabled margin account; " +
						"this instance will not start (other strategies are unaffected)")
				return nil
			}
		}
	}

	s.hedgeMarket, ok = s.hedgeSession.Market(s.SourceSymbol)
	if !ok {
		return fmt.Errorf("source session market %s is not defined", s.SourceSymbol)
	}

	s.makerMarket, ok = s.makerSession.Market(s.Symbol)
	if !ok {
		return fmt.Errorf("maker session market %s is not defined", s.Symbol)
	}

	s.simpleHedgeMode = s.isSimpleHedgeMode()

	if s.DryRun {
		s.logger.Warnf("xmaker is running in DRY-RUN mode: no real orders will be submitted")
	}

	if s.UseSandbox {
		balances := types.BalanceMap{
			s.hedgeMarket.BaseCurrency:  types.NewBalance(s.hedgeMarket.BaseCurrency, fixedpoint.NewFromFloat(50.0)),
			s.hedgeMarket.QuoteCurrency: types.NewBalance(s.hedgeMarket.QuoteCurrency, fixedpoint.NewFromFloat(10_000.0)),
		}

		customBalances := s.SandboxExchangeBalances
		if customBalances != nil {
			balances = types.BalanceMap{}
			for cur, balance := range customBalances {
				balances[cur] = types.NewBalance(cur, balance)
			}
		}

		s.logger.Warnf("using sandbox exchange to simulate hedge with balances: %+v", balances)

		sandboxEx := sandbox.New(s.hedgeSession.Exchange, s.hedgeSession.MarketDataStream, s.SourceSymbol, balances)

		if err := sandboxEx.Initialize(ctx); err != nil {
			return err
		}

		// replace the user data stream created in the exchange session
		userDataStream := sandboxEx.GetUserDataStream()
		s.hedgeSession.Exchange = sandboxEx
		s.hedgeSession.UserDataStream = userDataStream

		// rebind user data connectivity
		userDataConnectivity := types.NewConnectivity()
		userDataConnectivity.Bind(userDataStream)
		s.hedgeSession.UserDataConnectivity = userDataConnectivity

		// rebuild the connectivity group
		s.hedgeSession.Connectivity = types.NewConnectivityGroup(s.hedgeSession.MarketDataConnectivity, s.hedgeSession.UserDataConnectivity)
	}

	indicators := s.hedgeSession.Indicators(s.SourceSymbol)
	_ = indicators

	// restore state
	s.groupID = util.FNV32(instanceID)
	s.logger.Infof("using group id %d from fnv(%s)", s.groupID, instanceID)

	if s.Position == nil {
		s.Position = types.NewPositionFromMarket(s.makerMarket)
	}

	s.Position.Strategy = ID
	s.Position.StrategyInstanceID = instanceID

	if s.makerSession.MakerFeeRate.Sign() > 0 || s.makerSession.TakerFeeRate.Sign() > 0 {
		s.Position.SetExchangeFeeRate(
			types.ExchangeName(s.MakerExchange), types.ExchangeFee{
				MakerFeeRate: s.makerSession.MakerFeeRate,
				TakerFeeRate: s.makerSession.TakerFeeRate,
			},
		)
	}

	if s.hedgeSession.MakerFeeRate.Sign() > 0 || s.hedgeSession.TakerFeeRate.Sign() > 0 {
		s.Position.SetExchangeFeeRate(
			s.hedgeSession.Exchange.Name(), types.ExchangeFee{
				MakerFeeRate: s.hedgeSession.MakerFeeRate,
				TakerFeeRate: s.hedgeSession.TakerFeeRate,
			},
		)
	}

	if s.DryRun {
		s.logger.Infof("[dryRun] skip canceling all %s orders on startup", s.Symbol)
	} else if err := tradingutil.UniversalCancelAllOrders(ctx, s.makerSession.Exchange, s.Symbol, nil); err != nil {
		s.logger.WithError(err).Warnf("unable to cancel all orders: %v", err)
	}

	s.Position.UpdateMetrics(nil)
	bbgo.Notify("xmaker: %s position is restored", s.Symbol, s.Position)

	// restore position into the position exposure
	s.logger.Infof("restoring position into the exposure: %s", s.Position.GetBase().String())
	s.positionExposure.Open(s.Position.GetBase())

	if s.ProfitStats == nil {
		s.ProfitStats = &ProfitStats{
			ProfitStats:   types.NewProfitStats(s.makerMarket),
			MakerExchange: s.makerSession.ExchangeName,
		}
	}

	// initialize the price resolver
	var allMarkets types.MarketMap
	makerMarkets := s.makerSession.Markets()

	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		allMarkets = (types.MarketMap{}).Merge(makerMarkets)
		for sessionName := range s.SplitHedge.HedgeMarkets {
			if session, ok := sessions[sessionName]; ok {
				allMarkets = allMarkets.Merge(session.Markets())
			}
		}
	} else {
		sourceMarkets := s.hedgeSession.Markets()
		if len(sourceMarkets) == 0 {
			return fmt.Errorf("source exchange %s has no markets", s.hedgeSession.Exchange.Name())
		}

		allMarkets = makerMarkets.Merge(sourceMarkets)
	}

	// TODO: we can share this priceSolver across different instances
	s.priceSolver = pricesolver.NewSimplePriceResolver(allMarkets)

	s.hedgeSession.UserDataStream.OnTradeUpdate(s.priceSolver.UpdateFromTrade)

	updateFeeTokenPrice(s.makerSession, s.priceSolver, s.Position)
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		for sessionName := range s.SplitHedge.HedgeMarkets {
			if session, ok := sessions[sessionName]; ok {
				updateFeeTokenPrice(session, s.priceSolver, s.Position)
			}
		}
	} else {
		updateFeeTokenPrice(s.hedgeSession, s.priceSolver, s.Position)
	}

	profitFixSessions := []*bbgo.ExchangeSession{}
	for _, session := range sessions {
		profitFixSessions = append(profitFixSessions, session)
	}
	if err := s.fixProfit(ctx, profitFixSessions...); err != nil {
		s.logger.WithError(err).Warnf("profit fixer failure")
	} else {
		s.logger.Infof("last profit fix config: %+v", s.LastProfitFixConfig)
	}

	s.initPnLHistory(ctx)

	if s.SpreadMaker != nil && s.SpreadMaker.Enabled {
		s.SpreadMaker.dryRun = s.DryRun
		if err := s.SpreadMaker.Bind(s.tradingCtx, s.makerSession, s.Symbol, s.InstanceID()); err != nil {
			return err
		}
	}

	// allocate required isolated streams to the connectors
	adaptiveQuoteIntervalEnabled := s.AdaptiveQuoteInterval != nil && s.AdaptiveQuoteInterval.Enabled
	if (s.FastCancel != nil && s.FastCancel.Enabled) ||
		(s.EnableSignalMargin && s.SignalConfigList != nil && len(s.SignalConfigList.Signals) > 0) ||
		adaptiveQuoteIntervalEnabled {
		s.marketTradeStream = bbgo.NewMarketTradeStream(s.hedgeSession, s.SourceSymbol)
		s.marketTradeStream.OnMarketTrade(func(trade types.Trade) {
			s.lastPrice.Set(trade.Price)
		})
		s.connectorManager.Add(s.marketTradeStream)
	}

	// the adaptive quote interval derives its realized volatility from the source
	// market-trade stream allocated above, so it must be bound after that stream exists.
	if adaptiveQuoteIntervalEnabled {
		s.AdaptiveQuoteInterval.Bind(s.marketTradeStream, s.SourceSymbol, s.logger, s.metricsLabels)

		s.logger.Infof("adaptive quote interval enabled: realizedVolatility(lambda=%s, warmup=%d), interval range [%s, %s]",
			s.AdaptiveQuoteInterval.Lambda.String(), s.AdaptiveQuoteInterval.Warmup,
			s.AdaptiveQuoteInterval.MinInterval.Duration(), s.AdaptiveQuoteInterval.MaxInterval.Duration())
	}

	if s.EnableArbitrage {
		s.makerBookStream = bbgo.NewBookStream(s.hedgeSession, s.SourceSymbol)
		s.makerBook = types.NewStreamBook(s.Symbol, s.makerSession.ExchangeName)
		s.makerBook.BindStream(s.makerBookStream)
		s.connectorManager.Add(s.makerBookStream)
	}

	// TODO: replace the following stream book with HedgeMarket integration
	s.sourceBookStream = bbgo.NewBookStream(s.hedgeSession, s.SourceSymbol, types.SubscribeOptions{
		Depth: types.DepthLevelFull,
		Speed: types.SpeedLow,
	})
	s.connectorManager.Add(s.sourceBookStream)

	s.sourceBook = types.NewStreamBook(s.SourceSymbol, s.hedgeSession.ExchangeName)
	s.sourceBook.BindStream(s.sourceBookStream)
	s.depthSourceBook = types.NewDepthBook(s.sourceBook)

	if s.SourceBookUpdateMonitor != nil && s.SourceBookUpdateMonitor.Enabled {
		s.SourceBookUpdateMonitor.SetStrategy(s)
		s.SourceBookUpdateMonitor.Bind(s.sourceBook)
	}

	s.CircuitBreaker.OnPanic(
		func() {
			s.gracefulShutDown(context.Background())
			panic(fmt.Errorf("panic triggered the circuit breaker on %s %s", s.MakerExchange, s.Symbol))
		},
	)

	if s.EnableSignalMargin {
		s.logger.Infof("signal margin is enabled")

		if s.SignalReverseSideMargin == nil || s.SignalReverseSideMargin.Scale == nil {
			return errors.New("signalReverseSideMarginScale can not be nil when signal margin is enabled")
		}

		if s.SignalTrendSideMarginDiscount == nil || s.SignalTrendSideMarginDiscount.Scale == nil {
			return errors.New("signalTrendSideMarginScale can not be nil when signal margin is enabled")
		}

		scale, err := s.SignalReverseSideMargin.Scale.Scale()
		if err != nil {
			return err
		}

		minAdditionalMargin := scale.Call(0.0)
		middleAdditionalMargin := scale.Call(1.0)
		maxAdditionalMargin := scale.Call(2.0)
		s.logger.Infof(
			"signal margin range: %.2f%% @ 0.0 ~ %.2f%% @ 1.0 ~ %.2f%% @ 2.0",
			minAdditionalMargin*100.0,
			middleAdditionalMargin*100.0,
			maxAdditionalMargin*100.0,
		)
	}

	if s.SignalConfigList != nil {
		for _, signalConfig := range s.SignalConfigList.Signals {
			sigProvider := signalConfig.Signal
			if setter, ok := sigProvider.(signal.StreamBookSetter); ok {
				s.logger.Infof("setting stream book on signal %T", sigProvider)
				setter.SetStreamBook(s.sourceBook)
			}

			if setter, ok := sigProvider.(signal.MarketTradeStreamSetter); ok {
				s.logger.Infof("setting market trade stream on signal %T", sigProvider)
				setter.SetMarketTradeStream(s.marketTradeStream)
			}

			// pass logger to the signal provider
			if setter, ok := sigProvider.(interface {
				SetLogger(logger logrus.FieldLogger)
			}); ok {
				setter.SetLogger(s.logger.WithField("component", "signal"))
			}

			s.logger.Infof("binding session on signal %T", sigProvider)
			if err := sigProvider.Bind(s.tradingCtx, s.hedgeSession, s.SourceSymbol); err != nil {
				return err
			}
		}
	}

	s.activeMakerOrders = bbgo.NewActiveOrderBook(s.Symbol)
	s.activeMakerOrders.BindStream(s.makerSession.UserDataStream)

	s.orderTimingTracker = types.NewOrderTimingTracker(
		types.OttWithSymbol(s.Symbol),
		types.OttWithStrategy(ID, s.InstanceID()),
		types.OttWithLogger(s.logger.WithField("component", "orderTimingTracker")),
	)
	s.orderTimingTracker.StartPruning(s.tradingCtx, 0)
	s.makerSession.UserDataStream.OnOrderUpdate(types.OrderWith(s.Symbol, func(order types.Order) {
		recordOrderTimingUpdate(s.orderTimingTracker, order)
	}))

	// FastCancel caches s.activeMakerOrders, so it must be bound after the active order book is created.
	if s.FastCancel != nil && s.FastCancel.Enabled {
		if err := s.FastCancel.InitializeAndBind(sessions, s); err != nil {
			return fmt.Errorf("fastCancel setup error: %w", err)
		}
	}

	s.orderStore = core.NewOrderStore(s.Symbol)
	s.orderStore.BindStream(s.makerSession.UserDataStream)

	s.tradeCollector = core.NewTradeCollector(s.Symbol, s.Position, s.orderStore)
	s.tradeCollector.TradeStore().SetPruneEnabled(true)

	if s.NotifyTrade {
		s.tradeCollector.OnTrade(
			func(trade types.Trade, profit, netProfit fixedpoint.Value) {
				bbgo.Notify(trade)
			},
		)
	}

	s.tradeCollector.OnTrade(
		func(trade types.Trade, profit, netProfit fixedpoint.Value) {
			delta := trade.PositionDelta()

			// for direct hedge: trades from source session are always hedge trades
			if s.simpleHedgeMode {
				switch trade.Exchange {
				case s.hedgeSession.ExchangeName:
					s.positionExposure.Close(delta)
				case s.makerSession.ExchangeName:
					s.positionExposure.Open(delta)
				default:
				}
			} else {
				// for complex hedge like split hedge or synthetic hedge:
				// for example, split hedge should close the position exposure from the component itself
				if trade.Exchange == s.makerSession.ExchangeName {
					// spread maker: trades from maker session can be hedge trades only when spread maker is enabled and it's a spread maker order
					if s.SpreadMaker != nil && s.SpreadMaker.Enabled && s.SpreadMaker.orderStore.Exists(trade.OrderID) {
						s.positionExposure.Close(delta)
					} else {
						s.positionExposure.Open(delta)
					}
				}
			}

			s.ProfitStats.AddTrade(trade)
			s.orderTimingTracker.RecordTradeUpdate(trade, trade.Time.Time())
		},
	)

	// callbacks for RecordPosition
	s.tradeCollector.OnTrade(func(trade types.Trade, profit fixedpoint.Value, netProfit fixedpoint.Value) {
		if profit.Compare(fixedpoint.Zero) == 0 {
			s.Environment.RecordPosition(s.Position, trade, nil)
		}
	})

	s.tradeCollector.OnProfit(func(trade types.Trade, profit *types.Profit) {
		if profit == nil {
			return
		}

		s.Environment.RecordPosition(s.Position, trade, profit)

		atomic.AddInt64(&s.profitChanged, 1)
	})

	shouldNotifyProfit := func(trade types.Trade, profit *types.Profit) bool {
		amountThreshold := s.NotifyIgnoreSmallAmountProfitTrade
		if amountThreshold.IsZero() {
			return true
		} else if trade.QuoteQuantity.Sign() > 0 && trade.QuoteQuantity.Compare(amountThreshold) >= 0 {
			return true
		}

		return false
	}

	s.tradeCollector.OnProfit(
		func(trade types.Trade, profit *types.Profit) {
			// a simple guard - the behavior was changed at some timepoint
			if profit == nil {
				return
			}

			if s.CircuitBreaker != nil {
				s.CircuitBreaker.RecordProfit(profit.Profit, trade.Time.Time())
			}

			if shouldNotifyProfit(trade, profit) {
				bbgo.Notify(profit)
			}

			netProfitMarginHistogram.With(s.metricsLabels).Observe(profit.NetProfitMargin.Float64())
			s.ProfitStats.AddProfit(*profit)
			if s.pnlHistory != nil {
				s.pnlHistory.Add(profit)
			}
		},
	)

	s.tradeCollector.OnPositionUpdate(
		func(position *types.Position) {
			bbgo.Notify(position)
		},
	)

	s.tradeCollector.OnRecover(
		func(trade types.Trade) {
			bbgo.Notify("Recovered trade", trade)
		},
	)

	// bind two user data streams so that we can collect the trades together
	s.tradeCollector.BindStream(s.makerSession.UserDataStream)

	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		s.logger.Infof("split hedge is enabled: %+v", s.SplitHedge)
		if err := s.SplitHedge.InitializeAndBind(sessions, s); err != nil {
			return err
		}
	} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		s.logger.Infof("syntheticHedge is enabled: %+v", s.SyntheticHedge)
		if err := s.SyntheticHedge.InitializeAndBind(sessions, s); err != nil {
			return err
		}
	} else {
		s.orderStore.BindStream(s.hedgeSession.UserDataStream)
		s.tradeCollector.BindStream(s.hedgeSession.UserDataStream)
	}

	// setup borrowable asset workers
	var borrowableMarkets []*HedgeMarket
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		for _, hedgeMarket := range s.SplitHedge.hedgeMarketInstances {
			if !hedgeMarket.session.Margin {
				continue
			}
			borrowableMarkets = append(borrowableMarkets, hedgeMarket)
		}
	} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		for _, hedgeMarket := range append(s.SyntheticHedge.sourceMarkets(), s.SyntheticHedge.fiatMarket) {
			if !hedgeMarket.session.Margin {
				continue
			}
			borrowableMarkets = append(borrowableMarkets, hedgeMarket)
		}
	} else if s.hedgeSession.Margin {
		addBorrowableAssets(
			s.hedgeSession,
			s.hedgeMarket,
		)
	}
	for _, hedgeMarket := range borrowableMarkets {
		market := hedgeMarket.market
		addBorrowableAssets(
			hedgeMarket.session,
			market,
		)
	}
	// setup done, start establishing connectivity and workers
	delayDuration := s.ConnectionDelay.Duration()
	if delayDuration > 0 {
		s.logger.Infof("delaying for %s before establishing connectivity...", delayDuration)
		time.Sleep(delayDuration)
	}

	s.hedgeAccountSessions = s.collectHedgeAccountSessions()
	for _, session := range s.hedgeAccountSessions {
		if err := session.GetAccountValueCalculator().UpdatePrices(ctx); err != nil {
			return fmt.Errorf("unable to update prices of session %s: %w", session.Name, err)
		}

		if session.Margin {
			// the worker is shared by all strategy instances using the same session
			sessionworker.Start(ctx, session, debtQuotaWorkerID, &DebtQuotaWorker{logger: s.logger})
		}
	}

	s.initEquityCurve(ctx)

	s.sourceUserDataConnectivity = s.hedgeSession.UserDataConnectivity
	s.sourceMarketDataConnectivity = s.hedgeSession.MarketDataConnectivity

	s.connectivityGroup = types.NewConnectivityGroup(
		s.hedgeSession.UserDataConnectivity, s.makerSession.UserDataConnectivity,
	)

	// TODO: use connectivity group to ensure all connections are ready
	// for _, ctr := range s.connectors {
	// 	if err := ctr.Connect(s.tradingCtx); err != nil {
	// 		return err
	// 	}
	// }
	if s.connectorManager != nil {
		if err := s.connectorManager.Connect(s.tradingCtx); err != nil {
			return err
		}
	}

	go func() {
		s.logger.Infof("waiting for authentication connections to be ready...")

		select {
		case <-ctx.Done():

		case <-time.After(s.AuthTimeout.Duration()):
			s.connectivityGroup.DebugStates()
			s.logger.Panicf("authentication timeout, exiting...")

		case <-s.connectivityGroup.AllAuthedC(ctx):
		}

		s.logger.Infof("all user data streams are connected, starting workers...")

		if s.SplitHedge != nil && s.SplitHedge.Enabled {
			if err := s.SplitHedge.Start(s.tradingCtx); err != nil {
				s.logger.WithError(err).Errorf("failed to start split hedge")
			}
		} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
			if err := s.SyntheticHedge.Start(s.tradingCtx); err != nil {
				s.logger.WithError(err).Errorf("failed to start syntheticHedge")
			}
		}

		go s.accountUpdater(s.tradingCtx)
		go s.hedgeWorker(s.tradingCtx)
		go s.quoteWorker(s.tradingCtx)
		go s.houseCleanWorker(s.tradingCtx)

		if s.equityCurve != nil {
			go s.equityCurveWorker(s.tradingCtx) //nolint:contextcheck // tradingCtx is derived from ctx
		}

		if s.RecoverTrade {
			go s.tradeRecover(s.tradingCtx)
		}

	}()

	bbgo.OnShutdown(
		ctx, func(shutdownCtx context.Context, wg *sync.WaitGroup) {
			// defer work group done to mark the strategy as stopped
			defer wg.Done()
			s.gracefulShutDown(shutdownCtx)
		},
	)

	return nil
}

func (s *Strategy) gracefulShutDown(shutdownCtx context.Context) {
	bbgo.Notify("Shutting down %s %s", ID, s.Symbol, s.Position)

	// send stop signal to the quoteWorker
	close(s.stopQuoteWorkerC)
	<-s.quoteWorkerDoneC

	s.logger.Infof("quote worker is done, ensure that we have canceled all maker orders...")

	if s.SpreadMaker != nil && s.SpreadMaker.Enabled {
		makerOrder, err := s.SpreadMaker.cancelAndQueryOrder(shutdownCtx)
		if err != nil {
			s.logger.WithError(err).Errorf("unable to cancel spread maker orders")
		} else if makerOrder != nil {
			s.logger.Infof("spreadMaker orders are cancelled, current position: %s", s.Position)
		}
	}

	// make sure all orders are cancelled
	if s.DryRun {
		s.logger.Infof("[dryRun] skip canceling all %s orders on shutdown", s.Symbol)
	} else if err := tradingutil.UniversalCancelAllOrders(shutdownCtx, s.makerSession.Exchange, s.Symbol, nil); err != nil {
		s.logger.WithError(err).Errorf("graceful cancel order error")
	}

	if s.tradeCollector.Process() {
		s.logger.Infof("trade collector process found trades to process after quote worker is done")
	}

	// wait for a while to let the hedge worker to process the last position
	time.Sleep(s.HedgeInterval.Duration() * 5)

	// stop the hedge workers
	if s.SplitHedge != nil && s.SplitHedge.Enabled {
		if err := s.SplitHedge.Stop(shutdownCtx); err != nil {
			s.logger.WithError(err).Errorf("failed to stop splitHedge")
		}
	} else if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		if err := s.SyntheticHedge.Stop(shutdownCtx); err != nil {
			s.logger.WithError(err).Errorf("failed to stop syntheticHedge")
		}
	}

	s.cancelTrading()
	s.logger.Infof("canceling trading context and waiting for workers to stop...")
	s.wg.Wait()

	bbgo.Sync(shutdownCtx, s)
	s.logger.Infof("xmaker strategy synced: %s", s.InstanceID())
}

func isSignalSidePosition(signal float64, side types.SideType) bool {
	switch side {
	case types.SideTypeBuy:
		return signal > 0

	case types.SideTypeSell:
		return signal < 0

	}

	return false
}

func getPositionProfitPrice(side types.SideType, cost, profitRatio fixedpoint.Value) fixedpoint.Value {
	switch side {
	case types.SideTypeBuy:
		return cost.Mul(profitRatio.Add(fixedpoint.One))

	case types.SideTypeSell:
		return cost.Mul(fixedpoint.One.Sub(profitRatio))

	}

	return cost
}

func aggregatePriceVolumeSliceWithPriceFilter(
	side types.SideType,
	pvs types.PriceVolumeSlice,
	filterPrice fixedpoint.Value,
) types.PriceVolume {
	var totalVolume = fixedpoint.Zero
	var lastPrice = fixedpoint.Zero
	for _, pv := range pvs {
		if side == types.SideTypeSell && pv.Price.Compare(filterPrice) > 0 {
			break
		} else if side == types.SideTypeBuy && pv.Price.Compare(filterPrice) < 0 {
			break
		}

		lastPrice = pv.Price
		totalVolume = totalVolume.Add(pv.Volume)
	}

	return types.PriceVolume{
		Price:  lastPrice,
		Volume: totalVolume,
	}
}

func parseSymbolSelector(
	selector string, sessions map[string]*bbgo.ExchangeSession,
) (*bbgo.ExchangeSession, types.Market, error) {
	parts := strings.SplitN(selector, ".", 2)
	if len(parts) != 2 {
		return nil, types.Market{}, fmt.Errorf("invalid symbol selector: %s", selector)
	}

	sessionName, symbol := parts[0], parts[1]
	session, ok := sessions[sessionName]
	if !ok {
		return nil, types.Market{}, fmt.Errorf("session %s not found", sessionName)
	}

	market, ok := session.Market(symbol)
	if !ok {
		return nil, types.Market{}, fmt.Errorf("market %s not found in session %s", symbol, sessionName)
	}
	return session, market, nil
}

func (s *Strategy) fixProfit(ctx context.Context, sessions ...*bbgo.ExchangeSession) error {
	if needFix := s.StrategyProfitFixer.NeedsProfitFixing(); !needFix {
		return nil
	}

	if s.SyntheticHedge != nil && s.SyntheticHedge.Enabled {
		// need profit fixing and synthetic hedge is enabled
		return fmt.Errorf("profit fixing is not supported in synthetic hedge mode for %s", s.Symbol)
	}

	s.logger.Infof("running profit fixing with config: %+v", s.ProfitFixerConfig)
	bbgo.Notify("Fixing %s profitStats and position...", s.makerMarket.Symbol)
	position, profitStats, err := s.StrategyProfitFixer.Fix(
		ctx, s.Environment,
		nil,
		s.makerMarket,
		sessions,
		s.Position,
	)
	if err != nil {
		return err
	}

	bbgo.Notify("Fixed %s position", s.Symbol, position)
	bbgo.Notify("Fixed %s profitStats", s.Symbol, profitStats)

	if s.StrategyProfitFixer.ProfitFixerConfig.Apply {
		s.Position = position
		if s.InitialFund != nil {
			// the fixer rewrites the accumulated profit, keep the equity where it was
			s.InitialFund.AccumulatedNetProfit = s.InitialFund.AccumulatedNetProfit.
				Add(profitStats.AccumulatedNetProfit).
				Sub(s.ProfitStats.AccumulatedNetProfit)
		}
		s.ProfitStats.ProfitStats = profitStats
		s.Position.UpdateMetrics(nil)
	}
	return nil
}

func calculateSpread(a, b fixedpoint.Value) fixedpoint.Value {
	if a.IsZero() {
		return fixedpoint.Zero
	}
	return a.Sub(b).Div(a)
}
