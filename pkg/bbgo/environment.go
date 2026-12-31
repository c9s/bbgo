package bbgo

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"image/png"
	stdlog "log"
	"math/rand"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/grafana/pyroscope-go"
	"github.com/pkg/errors"
	"github.com/pquerna/otp"
	log "github.com/sirupsen/logrus"
	"github.com/slack-go/slack"
	"github.com/spf13/viper"
	"gopkg.in/tucnak/telebot.v2"

	"github.com/c9s/bbgo/pkg/envvar"
	"github.com/c9s/bbgo/pkg/exchange"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/interact"
	"github.com/c9s/bbgo/pkg/notifier/slacknotifier"
	"github.com/c9s/bbgo/pkg/notifier/telegramnotifier"
	"github.com/c9s/bbgo/pkg/rpcexport"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/service/bfxservice"
	googleservice "github.com/c9s/bbgo/pkg/service/google"
	"github.com/c9s/bbgo/pkg/slack/slacklog"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/asset"
	"github.com/c9s/bbgo/pkg/util"
)

func init() {
	// randomize pulling
	rand.New(rand.NewSource(time.Now().UnixNano()))
}

var defaultSyncBufferPeriod = 30 * time.Minute

// IsBackTesting is a global variable that indicates the current environment is back-test or not.
var IsBackTesting = false

var BackTestService service.BackTestable

func SetBackTesting(s service.BackTestable) {
	BackTestService = s
	IsBackTesting = s != nil
}

var LoadedExchangeStrategies = make(map[string]SingleExchangeStrategy)
var LoadedCrossExchangeStrategies = make(map[string]CrossExchangeStrategy)

// GetRegisteredStrategy returns the registered strategy struct value by the given id
func GetRegisteredStrategy(id string) (types.StrategyID, error) {
	if st, ok := LoadedExchangeStrategies[id]; ok {
		return st, nil
	}

	if st, ok := LoadedCrossExchangeStrategies[id]; ok {
		return st, nil
	}

	return nil, fmt.Errorf("strategy %s is not defined or registered, be sure to call the RegisterStrategy() func", id)
}

func RegisterStrategy(key string, s interface{}) {
	loaded := 0
	if d, ok := s.(SingleExchangeStrategy); ok {
		LoadedExchangeStrategies[key] = d
		loaded++
	}

	if d, ok := s.(CrossExchangeStrategy); ok {
		LoadedCrossExchangeStrategies[key] = d
		loaded++
	}

	if loaded == 0 {
		panic(fmt.Errorf("%T does not implement SingleExchangeStrategy or CrossExchangeStrategy", s))
	}
}

type SyncStatus int

const (
	SyncNotStarted SyncStatus = iota
	Syncing
	SyncDone
)

// Environment presents the real exchange data layer
type Environment struct {
	// built-in service
	DatabaseService   *service.DatabaseService
	OrderService      *service.OrderService
	TradeService      *service.TradeService
	ProfitService     *service.ProfitService
	PositionService   *service.PositionService
	BacktestService   service.BackTestable
	RewardService     *service.RewardService
	MarginService     *service.MarginService
	SyncService       *service.SyncService
	AccountService    *service.AccountService
	WithdrawService   *service.WithdrawService
	DepositService    *service.DepositService
	PersistentService *service.PersistenceServiceFacade
	ProfilingService  *pyroscope.Profiler

	// MarginInterestValuationService values the synced margin interests in USDT
	MarginInterestValuationService *service.MarginInterestValuationService

	// external services
	GoogleSpreadSheetService *googleservice.SpreadSheetService

	// startTime is the time of start point (which is used in the backtest)
	startTime time.Time

	// syncStartTime is the time point we want to start the sync (for trades and orders)
	syncStartTime time.Time
	syncMutex     sync.Mutex

	syncStatusMutex sync.Mutex
	syncStatus      SyncStatus
	syncConfig      *SyncConfig

	loggingConfig     *LoggingConfig
	environmentConfig *EnvironmentConfig

	sessions map[string]*ExchangeSession

	chainSessions ChainSessionMap

	// rpcRegistry holds every method bbgo components have exported for
	// remote invocation over gRPC. Lives on Environment (not Trader)
	// since it's the more fundamental, earlier-constructed object other
	// components naturally have access to.
	rpcRegistry *rpcexport.Registry
}

func NewEnvironment() *Environment {
	now := time.Now()
	return &Environment{
		// default trade scan time
		syncStartTime: now.AddDate(-1, 0, 0), // defaults to sync from 1 year ago
		sessions:      make(map[string]*ExchangeSession),
		chainSessions: make(ChainSessionMap),
		startTime:     now,

		syncStatus: SyncNotStarted,

		rpcRegistry: rpcexport.NewRegistry(),
	}
}

// RPCRegistry returns the registry of methods bbgo components have
// exported for remote invocation over gRPC. Always non-nil.
func (environ *Environment) RPCRegistry() *rpcexport.Registry {
	return environ.rpcRegistry
}

func (environ *Environment) Logger() log.FieldLogger {
	if environ.loggingConfig != nil && len(environ.loggingConfig.Fields) > 0 {
		return log.WithFields(environ.loggingConfig.Fields)
	}

	return log.StandardLogger()
}

func (environ *Environment) Session(name string) (*ExchangeSession, bool) {
	s, ok := environ.sessions[name]
	return s, ok
}

func (environ *Environment) Sessions() map[string]*ExchangeSession {
	return environ.sessions
}

func (environ *Environment) SetLogging(config *LoggingConfig) {
	environ.loggingConfig = config
}

func (environ *Environment) SelectSessions(names ...string) map[string]*ExchangeSession {
	if len(names) == 0 {
		return environ.sessions
	}

	sessions := make(map[string]*ExchangeSession)
	for _, name := range names {
		if s, ok := environ.Session(name); ok {
			sessions[name] = s
		}
	}

	return sessions
}

// ChainSession returns the on-chain session by name.
func (environ *Environment) ChainSession(name string) (*ChainSession, bool) {
	s, ok := environ.chainSessions[name]
	return s, ok
}

func (environ *Environment) ChainSessions() ChainSessionMap {
	return environ.chainSessions
}

func (environ *Environment) AddChainSession(name string, session *ChainSession) {
	environ.chainSessions[name] = session
}

// ConfigureChainSessions initializes the on-chain sessions defined in the
// config. Each session dials its RPC endpoints and verifies the chain id, so a
// misconfigured endpoint fails here instead of much later.
func (environ *Environment) ConfigureChainSessions(ctx context.Context, userConfig *Config) error {
	for name, session := range userConfig.ChainSessions {
		if err := session.Init(ctx, name); err != nil {
			return err
		}

		environ.AddChainSession(name, session)
	}

	return nil
}

// CloseChainSessions releases the RPC connections of all chain sessions.
func (environ *Environment) CloseChainSessions() {
	environ.chainSessions.Close()
}

func (environ *Environment) ConfigureDatabase(ctx context.Context, config *Config) error {
	// configureDB configures the database service based on the environment variable
	var dbDriver string
	var dbDSN string
	var extraPkgNames []string

	if config != nil && config.DatabaseConfig != nil {
		dbDriver = config.DatabaseConfig.Driver
		dbDSN = config.DatabaseConfig.DSN
		extraPkgNames = config.DatabaseConfig.ExtraMigrationPackages
	}

	if val, ok := os.LookupEnv("DB_DRIVER"); ok {
		dbDriver = val
	}

	if val, ok := os.LookupEnv("DB_DSN"); ok {
		dbDSN = val
	} else if val, ok := os.LookupEnv("SQLITE3_DSN"); ok && (dbDriver == "" || dbDriver == "sqlite3") {
		dbDSN = val
		dbDriver = "sqlite3"
	} else if val, ok := os.LookupEnv("MYSQL_URL"); ok && (dbDriver == "" || dbDriver == "mysql") {
		dbDSN = val
		dbDriver = "mysql"
	}

	// database is optional
	if dbDriver == "" || dbDSN == "" {
		return nil
	}

	return environ.ConfigureDatabaseDriver(ctx, dbDriver, dbDSN, extraPkgNames...)
}

func (environ *Environment) ConfigureDatabaseDriver(
	ctx context.Context, driver string, dsn string, extraPkgNames ...string,
) error {
	environ.DatabaseService = service.NewDatabaseService(driver, dsn)
	environ.DatabaseService.AddMigrationPackages(extraPkgNames...)

	err := environ.DatabaseService.Connect()
	if err != nil {
		return err
	}

	if err := environ.DatabaseService.Upgrade(ctx); err != nil {
		return err
	}

	// get the db connection pool object to create other services
	db := environ.DatabaseService.DB
	environ.OrderService = &service.OrderService{DB: db}
	environ.TradeService = &service.TradeService{DB: db}
	environ.RewardService = &service.RewardService{DB: db}
	environ.AccountService = &service.AccountService{DB: db}
	environ.ProfitService = &service.ProfitService{DB: db}
	environ.PositionService = &service.PositionService{DB: db}
	environ.MarginService = &service.MarginService{DB: db}
	environ.MarginInterestValuationService = &service.MarginInterestValuationService{DB: db}
	environ.WithdrawService = &service.WithdrawService{DB: db}
	environ.DepositService = &service.DepositService{DB: db}
	environ.SyncService = &service.SyncService{
		TradeService:    environ.TradeService,
		OrderService:    environ.OrderService,
		RewardService:   environ.RewardService,
		MarginService:   environ.MarginService,
		WithdrawService: &service.WithdrawService{DB: db},
		DepositService:  &service.DepositService{DB: db},
		FuturesService:  service.NewFuturesService(db),

		BitfinexFundingTradeService: &bfxservice.FundingTradeService{DB: db},

		MarginInterestValuationService: environ.MarginInterestValuationService,
	}

	return nil
}

// AddExchangeSession adds the existing exchange session or pre-created exchange session.
//
// Within one environment a session name refers to exactly one session, so it
// panics when the name is already taken: adding two sessions under one name is
// a mistake in the calling code, and silently replacing the first one would
// hide it. Use Session to look a name up first when it may exist.
func (environ *Environment) AddExchangeSession(name string, session *ExchangeSession) *ExchangeSession {
	if err := environ.addSession(name, session); err != nil {
		panic(err)
	}
	return session
}

// addSession adds session under name, or returns an error when the name is taken
func (environ *Environment) addSession(name string, session *ExchangeSession) error {
	if _, exists := environ.sessions[name]; exists {
		return fmt.Errorf("session %q is already defined", name)
	}

	environ.sessions[name] = session
	return nil
}

// AddExchange adds the given exchange with the session name, this is the default.
// Like AddExchangeSession, it panics when the name is already taken.
func (environ *Environment) AddExchange(name string, exchange types.Exchange) (session *ExchangeSession) {
	session = NewExchangeSession(name, exchange)
	return environ.AddExchangeSession(name, session)
}

func (environ *Environment) ConfigureService(ctx context.Context, srvConfig *ServiceConfig) error {
	if srvConfig.GoogleSpreadSheetService != nil {
		environ.GoogleSpreadSheetService = googleservice.NewSpreadSheetService(ctx, srvConfig.GoogleSpreadSheetService.JsonTokenFile, srvConfig.GoogleSpreadSheetService.SpreadSheetID)
	}

	return nil
}

func (environ *Environment) ConfigureProfiling(config *ProfilingConfig) (err error) {
	if !config.Enabled {
		return nil
	}

	if config.PyroscopeURL != "" {
		environ.ProfilingService, err = setupPyroscopeProfiling(GetCurrentEnv(), config.PyroscopeURL)
		if err != nil {
			return err
		}
	}

	return nil
}

// ConfigureExchangeSessions creates the exchange sessions of the config, or
// the ones found in the environment variables when the config defines neither
// exchange sessions nor chain sessions.
//
// In a backtest it creates none. A backtest does not run on the live
// sessions: it adds a simulated session under the name of each live session it
// stands in for, and a session name refers to one session.
func (environ *Environment) ConfigureExchangeSessions(userConfig *Config) error {
	if IsBackTesting {
		log.Warnf("backtesting: the exchange sessions of the config are not created, the backtest adds its own")
		return nil
	}

	// if sessions are not defined, we detect the sessions automatically.
	// A config with only chain sessions means it: it must not connect to
	// whatever exchange account happens to have its keys in the environment.
	if len(userConfig.Sessions) == 0 && len(userConfig.ChainSessions) > 0 {
		return nil
	}

	if len(userConfig.Sessions) == 0 {
		return environ.AddExchangesByViperKeys()
	}

	return environ.AddExchangesFromSessionConfig(userConfig.Sessions)
}

func (environ *Environment) AddExchangesByViperKeys() error {
	for n := range types.SupportedExchanges {
		if viper.IsSet(string(n) + "-api-key") {
			exMinimal, err := exchange.NewWithEnvVarPrefix(n, "")
			if err != nil {
				return err
			}

			if ex, ok := exMinimal.(types.Exchange); ok {
				if err := environ.addSession(n.String(), NewExchangeSession(n.String(), ex)); err != nil {
					return err
				}
			} else {
				log.Errorf("exchange %T does not implement types.Exchange", exMinimal)
			}
		}
	}

	return nil
}

func (environ *Environment) AddExchangesFromSessionConfig(sessions map[string]*ExchangeSession) error {
	if err := environ.validateSessionNames(sessions); err != nil {
		return err
	}

	for sessionName, session := range sessions {
		if err := session.InitExchange(sessionName, nil); err != nil {
			return err
		}

		if err := environ.addSession(sessionName, session); err != nil {
			return err
		}
	}

	return nil
}

// validateSessionNames checks the configured session names before any of them
// is created:
//
//   - every name is an identifier (types.ValidateIdentifier)
//   - no name is already taken by a session of the environment
//
// The name identifies the session outside the process too, e.g. as a key of
// the rows synced for it, so a bad or a duplicate name stops bbgo here, before
// any row is written under it. Every problem is reported, not only the first.
func (environ *Environment) validateSessionNames(sessions map[string]*ExchangeSession) error {
	names := make([]string, 0, len(sessions))
	for name := range sessions {
		names = append(names, name)
	}
	slices.Sort(names)

	var problems []string
	for _, name := range names {
		if err := types.ValidateIdentifier(name); err != nil {
			problems = append(problems, err.Error())
			continue
		}

		if _, exists := environ.sessions[name]; exists {
			problems = append(problems, fmt.Sprintf("session %q is already defined", name))
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("invalid session name: %s", strings.Join(problems, "; "))
	}

	return nil
}

func (environ *Environment) IsBackTesting() bool {
	return environ.BacktestService != nil
}

// Init prepares the data that will be used by the strategies
func (environ *Environment) Init(ctx context.Context) (err error) {
	for n := range environ.sessions {
		var session = environ.sessions[n]
		if err = session.Init(ctx, environ); err != nil {
			// we can skip initialized sessions
			if err != ErrSessionAlreadyInitialized {
				return err
			}
		}
	}

	return
}

// Start initializes the symbols data streams
func (environ *Environment) Start(ctx context.Context) (err error) {
	for n := range environ.sessions {
		var session = environ.sessions[n]
		if err = session.InitSymbols(ctx, environ); err != nil {
			return err
		}
	}
	return
}

func (environ *Environment) SetStartTime(t time.Time) *Environment {
	environ.startTime = t
	return environ
}

func (environ *Environment) StartTime() time.Time {
	return environ.startTime
}

// SetSyncStartTime overrides the default trade scan time (-7 days)
func (environ *Environment) SetSyncStartTime(t time.Time) *Environment {
	environ.syncStartTime = t
	return environ
}

// SyncStartTime returns the start time of the sync: sync.since after the
// startup sync, otherwise the default of one year ago.
func (environ *Environment) SyncStartTime() time.Time {
	return environ.syncStartTime
}

// BindSync binds the database writers of sync.userDataStream to the sessions.
// The futures position writers it starts run until ctx is done.
func (environ *Environment) BindSync(ctx context.Context, config *SyncConfig) {
	// skip this if we are running back-test
	if environ.BacktestService != nil {
		return
	}

	// If trade service is configured, we have the db configured
	if environ.TradeService == nil {
		return
	}

	if config == nil || config.UserDataStream == nil {
		return
	}

	environ.syncConfig = config

	tradeWriterCreator := func(session *ExchangeSession) func(trade types.Trade) {
		return func(trade types.Trade) {
			trade.IsMargin = session.Margin
			trade.IsFutures = session.Futures
			if session.Margin {
				trade.IsIsolated = session.IsolatedMargin
			} else if session.Futures {
				trade.IsIsolated = session.IsolatedFutures
			}

			// The StrategyID field and the PnL field needs to be updated by the strategy.
			// trade.StrategyID, trade.PnL
			if err := environ.TradeService.Insert(trade); err != nil {
				log.WithError(err).Errorf("trade insert error: %+v", trade)
			}
		}
	}

	orderWriterCreator := func(session *ExchangeSession) func(order types.Order) {
		return func(order types.Order) {
			order.IsMargin = session.Margin
			order.IsFutures = session.Futures
			if session.Margin {
				order.IsIsolated = session.IsolatedMargin
			} else if session.Futures {
				order.IsIsolated = session.IsolatedFutures
			}

			switch order.Status {
			case types.OrderStatusFilled, types.OrderStatusCanceled:
				if order.ExecutedQuantity.Sign() > 0 {
					if err := environ.OrderService.Insert(order); err != nil {
						log.WithError(err).Errorf("order insert error: %+v", order)
					}
				}
			}
		}
	}

	for _, session := range environ.sessions {
		// avoid using the iterator variable.
		s2 := session

		// a session whose execution feed persists has its trades and orders
		// written by the feed, which also writes what the stream missed;
		// binding the stream writers too would write every record twice
		feed := session.ExecutionFeed()
		feedPersists := feed != nil && feed.Persists()
		if feedPersists && (config.UserDataStream.Trades || config.UserDataStream.FilledOrders) {
			log.Infof("session %s: the execution feed writes the trades and orders, sync.userDataStream.trades and filledOrders are skipped", session.Name)
		}

		// if trade sync is on, we will write all received trades
		if config.UserDataStream.Trades && !feedPersists {
			tradeWriter := tradeWriterCreator(s2)
			session.UserDataStream.OnTradeUpdate(tradeWriter)
		}

		if config.UserDataStream.FilledOrders && !feedPersists {
			orderWriter := orderWriterCreator(s2)
			session.UserDataStream.OnOrderUpdate(orderWriter)
		}

		// setup sync for futures position risk
		if config.UserDataStream.FuturesPosition {
			if environ.SyncService == nil || environ.SyncService.FuturesService == nil {
				log.Warnf(
					"futures position sync is enabled but SyncService is not properly configured, futures position sync disabled: %s",
					session.Name,
				)
				continue
			}
			if !session.Futures {
				continue
			}

			ex, ok := session.Exchange.(service.ExchangeFuturesService)
			if !ok {
				continue
			}

			writer := newFuturesPositionWriter(
				ex,
				environ.SyncService.FuturesService,
				config.UserDataStream.FuturesPositionQuietPeriod.Duration(),
				config.UserDataStream.FuturesPositionSyncInterval.Duration(),
				log.WithField("session", session.Name),
			)
			go writer.Run(ctx)

			// follow the feed's trades when it persists, so that a trade
			// the stream missed updates the position risk too
			if feedPersists {
				feed.OnTradeUpdate(writer.Notify)
			} else {
				session.UserDataStream.OnTradeUpdate(writer.Notify)
			}
		}
	}
}

func (environ *Environment) Connect(ctx context.Context) error {
	log.Debugf("starting interaction...")
	if err := interact.Start(ctx); err != nil {
		return err
	}

	for n := range environ.sessions {
		// avoid using the placeholder variable for the session because we use that in the callbacks
		var session = environ.sessions[n]
		var logger = log.WithField("session", n)

		if len(session.Subscriptions) == 0 {
			logger.Warnf("exchange session %s has no subscriptions", session.Name)
		} else {
			// add the subscribe requests to the stream
			for _, s := range session.Subscriptions {
				logger.Infof("subscribing %s %s %v", s.Symbol, s.Channel, s.Options)
				session.MarketDataStream.Subscribe(s.Channel, s.Symbol, s.Options)
			}
		}

		logger.Infof("connecting %s market data stream...", session.Name)
		if err := session.MarketDataStream.Connect(ctx); err != nil {
			return err
		}

		if !session.PublicOnly {
			logger.Infof("connecting %s user data stream...", session.Name)
			if err := session.UserDataStream.Connect(ctx); err != nil {
				return err
			}
		}
	}

	return nil
}

func (environ *Environment) IsSyncing() (status SyncStatus) {
	environ.syncStatusMutex.Lock()
	status = environ.syncStatus
	environ.syncStatusMutex.Unlock()
	return status
}

func (environ *Environment) setSyncing(status SyncStatus) {
	environ.syncStatusMutex.Lock()
	environ.syncStatus = status
	environ.syncStatusMutex.Unlock()
}

func (environ *Environment) syncWithUserConfig(ctx context.Context, userConfig *Config) error {
	sessions := environ.sessions
	selectedSessions := userConfig.Sync.Sessions
	if len(selectedSessions) > 0 {
		sessions = environ.SelectSessions(selectedSessions...)
	}

	since := defaultSyncSinceTime()
	if userConfig.Sync.Since != nil {
		since = userConfig.Sync.Since.Time()
	}

	environ.SetSyncStartTime(since)

	// sessionSymbolsMap is a map of session name to the symbols that need to be synced for that session.
	sessionSymbolsMap, restSymbols := categorizeSyncSymbol(userConfig.Sync.Symbols)
	for name := range sessionSymbolsMap {
		if _, ok := sessions[name]; !ok {
			log.Warnf("adding not selected session %s since it has symbols defined for sync", name)
			if sess, exists := environ.Session(name); exists {
				sessions[name] = sess
			} else {
				log.Warnf("session %s is not defined but has symbols defined for sync, skipping...", name)
			}
		}
	}
	for _, session := range sessions {
		if session.IsInMaintenance() {
			log.Infof("session %s is in maintenance mode, skipping sync", session.Name)
			continue
		}

		var syncSymbols []string
		// if there are session specific symbols defined, we use those.
		// Otherwise we use the rest symbols that are not categorized into any session.
		if ss, ok := sessionSymbolsMap[session.Name]; ok {
			syncSymbols = append(syncSymbols, ss...)
		} else {
			syncSymbols = append(syncSymbols, restSymbols...)
		}

		if err := environ.syncSession(ctx, session, since, syncSymbols...); err != nil {
			return err
		}

		if userConfig.Sync.DepositHistory {
			if err := environ.SyncService.SyncDepositHistory(ctx, session.Exchange, since); err != nil {
				return err
			}
		}

		if userConfig.Sync.WithdrawHistory {
			if err := environ.SyncService.SyncWithdrawHistory(ctx, session.Exchange, since); err != nil {
				return err
			}
		}

		if userConfig.Sync.RewardHistory {
			if err := environ.SyncService.SyncRewardHistory(ctx, session.Exchange, since); err != nil {
				return err
			}
		}

		if userConfig.Sync.MarginHistory {
			if err := environ.SyncService.SyncMarginHistory(ctx, session.Exchange,
				session.Name,
				since,
				userConfig.Sync.MarginAssets...); err != nil {
				return err
			}
		}

		if err := environ.SyncService.SyncBitfinexFundingTrades(
			ctx, session.Exchange, since, userConfig.Sync.FundingTradeSymbols...,
		); err != nil {
			return err
		}
	}

	if err := verifyRecords(
		ctx,
		environ.sessions,
		environ.OrderService,
		environ.TradeService,
		userConfig,
	); err != nil {
		log.WithError(err).Warn("trade record verification failed")
	}

	return nil
}

// Sync syncs all registered exchange sessions
func (environ *Environment) Sync(ctx context.Context, userConfig ...*Config) error {
	if environ.SyncService == nil {
		return nil
	}

	environ.syncMutex.Lock()
	defer environ.syncMutex.Unlock()

	environ.setSyncing(Syncing)
	defer environ.setSyncing(SyncDone)

	// sync by the defined user config
	if len(userConfig) > 0 && userConfig[0] != nil && userConfig[0].Sync != nil {
		return environ.syncWithUserConfig(ctx, userConfig[0])
	}

	// the default sync logics
	since := defaultSyncSinceTime()
	for _, session := range environ.sessions {
		if session.IsInMaintenance() {
			log.Infof("session %s is in maintenance mode, skipping sync", session.Name)
			continue
		}

		if err := environ.syncSession(ctx, session, since); err != nil {
			return err
		}
	}

	return nil
}

func (environ *Environment) RecordAsset(t time.Time, session *ExchangeSession, assets asset.Map) {
	// skip for back-test
	if environ.BacktestService != nil {
		return
	}

	if environ.DatabaseService == nil || environ.AccountService == nil {
		return
	}

	if err := environ.AccountService.InsertAsset(
		t,
		session.Name,
		session.ExchangeName,
		session.SubAccount,
		session.Margin,
		session.IsolatedMargin,
		session.IsolatedMarginSymbol,
		assets); err != nil {
		log.WithError(err).Errorf("can not insert asset record")
	}
}

func (environ *Environment) RecordPosition(position *types.Position, trade types.Trade, profit *types.Profit) {
	// skip for back-test
	if environ.BacktestService != nil {
		return
	}

	if environ.DatabaseService == nil || environ.ProfitService == nil || environ.PositionService == nil {
		return
	}

	// guard: set profit info to position if the strategy info is empty
	if profit != nil {
		if position.Strategy == "" && profit.Strategy != "" {
			position.Strategy = profit.Strategy
		}

		if position.StrategyInstanceID == "" && profit.StrategyInstanceID != "" {
			position.StrategyInstanceID = profit.StrategyInstanceID
		}
	}

	log.Infof("recordPosition: position = %s, trade = %+v, profit = %+v", position.Base.String(), trade, profit)
	if profit != nil {
		if err := environ.PositionService.Insert(position, trade, profit.Profit, profit.NetProfit); err != nil {
			log.WithError(err).Errorf("can not insert position record")
		}

		if err := environ.ProfitService.Insert(*profit); err != nil {
			log.WithError(err).Errorf("can not insert profit record: %+v", profit)
		}
	} else {
		if err := environ.PositionService.Insert(position, trade, fixedpoint.Zero, fixedpoint.Zero); err != nil {
			log.WithError(err).Errorf("can not insert position record")
		}
	}
}

// ErrProfitServiceNotAvailable is returned when there is no database to read the profits from
var ErrProfitServiceNotAvailable = errors.New("profit service is not available")

// QueryLastProfits returns the latest profits recorded by RecordPosition, the newest first.
// Like RecordPosition, it does not touch the database in back-test.
func (environ *Environment) QueryLastProfits(
	ctx context.Context, options service.ProfitQueryOptions, limit uint64,
) ([]types.Profit, error) {
	if environ.BacktestService != nil || environ.DatabaseService == nil || environ.ProfitService == nil {
		return nil, ErrProfitServiceNotAvailable
	}

	return environ.ProfitService.QueryLast(ctx, options, limit)
}

func (environ *Environment) SyncSession(ctx context.Context, session *ExchangeSession, defaultSymbols ...string) error {
	if session.IsInMaintenance() {
		log.Infof("session %s is in maintenance mode, skipping SyncSession", session.Name)
		return nil
	}

	if environ.SyncService == nil {
		return nil
	}

	environ.syncMutex.Lock()
	defer environ.syncMutex.Unlock()

	environ.setSyncing(Syncing)
	defer environ.setSyncing(SyncDone)

	since := defaultSyncSinceTime()
	return environ.syncSession(ctx, session, since, defaultSymbols...)
}

func (environ *Environment) syncSession(
	ctx context.Context, session *ExchangeSession, syncStartTime time.Time, defaultSymbols ...string,
) error {
	if session.IsInMaintenance() {
		log.Infof("session %s is in maintenance mode, skipping sync", session.Name)
		return nil
	}
	symbols, err := session.getSessionSymbols(defaultSymbols...)
	if err != nil {
		return err
	}

	log.Infof("syncing symbols %v from session %s", symbols, session.Name)

	syncBufferPeriod := -defaultSyncBufferPeriod
	if environ.environmentConfig != nil && environ.environmentConfig.SyncBufferPeriod != nil {
		syncBufferPeriod = -environ.environmentConfig.SyncBufferPeriod.Duration()
	}

	if syncBufferPeriod > 0 {
		log.Warnf("syncBufferPeriod should be a negative number, given: %d", syncBufferPeriod)
	}

	syncEndTime := time.Now().Add(syncBufferPeriod)
	return environ.SyncService.SyncSessionSymbols(ctx, session.Exchange, syncStartTime, syncEndTime, symbols...)
}

func (environ *Environment) ConfigureNotificationSystem(ctx context.Context, userConfig *Config) error {
	// setup default notification config
	if userConfig.Notifications == nil {
		userConfig.Notifications = &NotificationConfig{}
	}

	var isolation = GetIsolationFromContext(ctx)
	var persistence = isolation.persistenceServiceFacade.Get()

	// check if telegram bot token is defined
	telegramBotToken := viper.GetString("telegram-bot-token")

	// the interaction (OTP / auth) subsystem is only meaningful when there is a
	// messenger (currently only telegram) that can actually send or receive it.
	// skip it entirely when telegram is not configured so bbgo does not touch
	// persistence or attempt any network dial when no notifier is set up at all.
	if len(telegramBotToken) > 0 {
		if err := environ.setupInteraction(persistence); err != nil {
			return err
		}
	}

	// setup slack
	slackToken := cmp.Or(viper.GetString("slack-bot-token"), viper.GetString("slack-token"))
	if len(slackToken) > 0 && userConfig.Notifications != nil {
		environ.setupSlack(userConfig, slackToken, persistence)
	}

	if len(telegramBotToken) > 0 {
		if err := environ.setupTelegram(userConfig, telegramBotToken, persistence); err != nil {
			return err
		}
	}

	if userConfig.Notifications != nil {
		if err := environ.ConfigureNotification(userConfig.Notifications); err != nil {
			return err
		}
	}

	return nil
}

func (environ *Environment) ConfigureNotification(config *NotificationConfig) error {
	if config.Switches != nil {
		if config.Switches.Trade {
			tradeHandler := func(trade types.Trade) {
				Notify(trade)
			}

			for _, session := range environ.sessions {
				session.UserDataStream.OnTradeUpdate(tradeHandler)
			}
		}

		if config.Switches.OrderUpdate {
			orderUpdateHandler := func(order types.Order) {
				Notify(order)
			}

			for _, session := range environ.sessions {
				session.UserDataStream.OnOrderUpdate(orderUpdateHandler)
			}
		}
	}

	return nil
}

// getAuthStoreID returns the authentication store id
// if telegram bot token is defined, the bot id will be used.
// if not, env var $USER will be used.
// if both are not defined, a default "default" will be used.
func getAuthStoreID() string {
	telegramBotToken := viper.GetString("telegram-bot-token")
	if len(telegramBotToken) > 0 {
		tt := strings.Split(telegramBotToken, ":")
		return tt[0]
	}

	userEnv := os.Getenv("USER")
	if userEnv != "" {
		return userEnv
	}

	return "default"
}

func (environ *Environment) setupInteraction(persistence service.PersistenceService) error {
	var otpQRCodeImagePath = "otp.png"
	var key *otp.Key
	var keyURL string
	var authStore = environ.getAuthStore(persistence)

	if v, ok := envvar.Bool("FLUSH_OTP_KEY"); v && ok {
		log.Warnf("flushing otp key...")
		if err := authStore.Reset(); err != nil {
			return err
		}
	}

	if err := authStore.Load(&keyURL); err != nil {
		log.Warnf("telegram session not found, generating new one-time password key for new telegram session...")

		newKey, err := setupNewOTPKey(otpQRCodeImagePath)
		if err != nil {
			return errors.Wrapf(err, "failed to setup totp (time-based one time password) key")
		}

		key = newKey
		keyURL = key.URL()
		if err := authStore.Save(keyURL); err != nil {
			return err
		}

		printOtpAuthGuide(otpQRCodeImagePath)

	} else if keyURL != "" {
		key, err = otp.NewKeyFromURL(keyURL)
		if err != nil {
			log.WithError(err).Errorf("can not load otp key from url: %s, generating new otp key", keyURL)

			newKey, err := setupNewOTPKey(otpQRCodeImagePath)
			if err != nil {
				return errors.Wrapf(err, "failed to setup totp (time-based one time password) key")
			}

			key = newKey
			keyURL = key.URL()
			if err := authStore.Save(keyURL); err != nil {
				return err
			}

			printOtpAuthGuide(otpQRCodeImagePath)
		} else {
			log.Infof("otp key loaded: %s", util.MaskKey(key.Secret()))
			printOtpAuthGuide(otpQRCodeImagePath)
		}
	}

	authStrict := false
	authMode := interact.AuthModeToken
	authToken := viper.GetString("telegram-bot-auth-token")

	if authToken != "" && key != nil {
		authStrict = true
	} else if authToken != "" {
		authMode = interact.AuthModeToken
	} else if key != nil {
		authMode = interact.AuthModeOTP
	}

	if authMode == interact.AuthModeToken {
		log.Debugf("found interaction auth token, using token mode for authorization...")
		printAuthTokenGuide(authToken)
	}

	interact.AddCustomInteraction(&interact.AuthInteract{
		Strict: authStrict,
		Mode:   authMode,
		Token:  authToken, // can be empty string here
		// pragma: allowlist nextline secret
		OneTimePasswordKey: key, // can be nil here
	})
	return nil
}

func (environ *Environment) getAuthStore(persistence service.PersistenceService) service.Store {
	id := getAuthStoreID()
	return persistence.NewStore("bbgo", "auth", id)
}

func (environ *Environment) setupSlack(userConfig *Config, slackToken string, persistence service.PersistenceService) {
	conf := userConfig.Notifications.Slack
	if conf == nil {
		return
	}

	if !strings.HasPrefix(slackToken, "xoxb-") {
		log.Error("SLACK_BOT_TOKEN must have the prefix \"xoxb-\".")
		return
	}

	if conf.ErrorChannel != "" {
		if !conf.DisableErrorHook {
			log.Debugf("found slack configured, setting up log hook...")
			log.AddHook(slacklog.NewLogHook(slackToken, conf.ErrorChannel))
		}
	}

	log.Debugf("adding slack notifier with default channel: %s", conf.DefaultChannel)

	var slackOpts = []slack.Option{
		slack.OptionLog(stdlog.New(os.Stdout, "api: ", stdlog.Lshortfile|stdlog.LstdFlags)),
	}

	// app-level token (for specific api)
	slackAppToken := viper.GetString("slack-app-token")
	hasSlackAppToken := len(slackAppToken) > 0
	if hasSlackAppToken {
		if !strings.HasPrefix(slackAppToken, "xapp-") {
			log.Errorf("SLACK_APP_TOKEN must have the prefix \"xapp-\".")
			return
		}

		slackOpts = append(slackOpts, slack.OptionAppLevelToken(slackAppToken))
	}

	if b, ok := envvar.Bool("DEBUG_SLACK"); ok {
		slackOpts = append(slackOpts, slack.OptionDebug(b))
	}

	var client = slack.New(slackToken, slackOpts...)

	var notifierOpts []slacknotifier.NotifyOption
	if conf.QueueSize > 0 {
		notifierOpts = append(notifierOpts, slacknotifier.OptionQueueSize(conf.QueueSize))
	}

	var notifier = slacknotifier.New(client, conf.DefaultChannel, notifierOpts...)
	Notification.AddNotifier(notifier)

	if hasSlackAppToken && conf.EnableInteraction {
		// allocate a store, so that we can save the chatID for the owner
		var messenger = interact.NewSlack(client)
		var sessions = interact.SlackSessionMap{}
		var sessionStore = persistence.NewStore("bbgo", "slack")
		if err := sessionStore.Load(&sessions); err != nil {

		} else {
			// TODO: this is not necessary for slack, but we should find a way to restore the sessions
			/*
				for _, session := range sessions {
					if session.IsAuthorized() {
						// notifier.AddChat(session.Chat)
					}
				}
				messenger.RestoreSessions(sessions)
				messenger.OnAuthorized(func(userSession *interact.SlackSession) {
					if userSession.IsAuthorized() {
						// notifier.AddChat(userSession.Chat)
					}
				})
			*/
		}
		interact.AddMessenger(messenger)
	}
}

func (environ *Environment) setupTelegram(
	userConfig *Config, telegramBotToken string, persistence service.PersistenceService,
) error {
	tt := strings.Split(telegramBotToken, ":")
	telegramID := tt[0]

	bot, err := telebot.NewBot(telebot.Settings{
		// You can also set custom API URL.
		// If field is empty it equals to "https://api.telegram.org".
		// URL: "http://195.129.111.17:8012",
		Token:  telegramBotToken,
		Poller: &telebot.LongPoller{Timeout: 10 * time.Second},
	})

	if err != nil {
		return err
	}

	var opts []telegramnotifier.Option
	if userConfig.Notifications != nil && userConfig.Notifications.Telegram != nil {
		log.Infof("telegram broadcast is enabled")
		opts = append(opts, telegramnotifier.UseBroadcast())
	}

	var notifier = telegramnotifier.New(bot, opts...)
	Notification.AddNotifier(notifier)

	log.AddHook(telegramnotifier.NewLogHook(notifier))

	// allocate a store, so that we can save the chatID for the owner
	var messenger = interact.NewTelegram(bot)

	var sessions = interact.TelegramSessionMap{}
	var sessionStore = persistence.NewStore("bbgo", "telegram", telegramID)
	if err := sessionStore.Load(&sessions); err != nil {
		if err != service.ErrPersistenceNotExists {
			log.WithError(err).Errorf("unexpected persistence error")
		}
	} else {
		for _, session := range sessions {
			if session.IsAuthorized() {
				notifier.AddChat(session.Chat)
			}
		}

		// you must restore the session after the notifier updates
		messenger.RestoreSessions(sessions)
	}

	messenger.OnAuthorized(func(userSession *interact.TelegramSession) {
		if userSession.IsAuthorized() {
			notifier.AddChat(userSession.Chat)
		}

		log.Infof("user session %d got authorized, saving telegram sessions...", userSession.User.ID)
		if err := sessionStore.Save(messenger.Sessions()); err != nil {
			log.WithError(err).Errorf("telegram session save error")
		}
	})

	interact.AddMessenger(messenger)
	return nil
}

func setupPyroscopeProfiling(env string, pyroscopeURL string) (profile *pyroscope.Profiler, err error) {
	namespace := "bbgo"
	hostName := os.Getenv("HOSTNAME")
	log.Infof("profiling is enabled: %s, namespace: %s, hostName: %s", pyroscopeURL, namespace, hostName)

	return pyroscope.Start(pyroscope.Config{
		ApplicationName: fmt.Sprintf("bbgo.%s", hostName),
		// The tags is used for filtering the profiles in the pyroscope dashboard.
		Tags: map[string]string{
			"environment": env,
			"namespace":   namespace,
		},
		ServerAddress: pyroscopeURL,
		Logger:        log.StandardLogger(),
		ProfileTypes: []pyroscope.ProfileType{
			pyroscope.ProfileCPU,
			pyroscope.ProfileInuseObjects,
			pyroscope.ProfileAllocObjects,
			pyroscope.ProfileInuseSpace,
			pyroscope.ProfileAllocSpace,
			pyroscope.ProfileGoroutines,
			pyroscope.ProfileMutexCount,
			pyroscope.ProfileMutexDuration,
			pyroscope.ProfileBlockCount,
			pyroscope.ProfileBlockDuration,
		},
		DisableGCRuns: false,
	})
}

func writeOTPKeyAsQRCodePNG(key *otp.Key, imagePath string) error {
	// Convert TOTP key into a PNG
	var buf bytes.Buffer
	img, err := key.Image(512, 512)
	if err != nil {
		return err
	}

	if err := png.Encode(&buf, img); err != nil {
		return err
	}

	if err := os.WriteFile(imagePath, buf.Bytes(), 0644); err != nil {
		return err
	}

	return nil
}

// setupNewOTPKey generates a new otp key and save the secret as a qrcode image
func setupNewOTPKey(qrcodeImagePath string) (*otp.Key, error) {
	key, err := service.NewDefaultTotpKey()
	if err != nil {
		return nil, errors.Wrapf(err, "failed to setup totp (time-based one time password) key")
	}

	printOtpKey(key)

	if err := writeOTPKeyAsQRCodePNG(key, qrcodeImagePath); err != nil {
		return nil, err
	}

	return key, nil
}

func printOtpKey(key *otp.Key) {
	fmt.Println("")
	fmt.Println("====================================================================")
	fmt.Println("               PLEASE STORE YOUR OTP KEY SAFELY                     ")
	fmt.Println("====================================================================")
	fmt.Printf("  Issuer:       %s\n", key.Issuer())
	fmt.Printf("  AccountName:  %s\n", key.AccountName())
	fmt.Printf("  Secret:       %s\n", key.Secret())
	fmt.Printf("  Key URL:      %s\n", key.URL())
	fmt.Println("====================================================================")
	fmt.Println("")
}

func printOtpAuthGuide(qrcodeImagePath string) {
	fmt.Printf(`
To scan your OTP QR code, please run the following command:
	
	open %s

For telegram, send the auth command with the generated one-time password to the bbgo bot you created to enable the notification:

	/auth

`, qrcodeImagePath)
}

func printAuthTokenGuide(token string) {
	fmt.Printf(`
For telegram, send the following command to the bbgo bot you created to enable the notification:

	/auth

And then enter your token

	%s

`, token)
}

func (session *ExchangeSession) getSessionSymbols(defaultSymbols ...string) ([]string, error) {
	if session.IsolatedMargin {
		return []string{session.IsolatedMarginSymbol}, nil
	}

	if len(defaultSymbols) > 0 {
		return defaultSymbols, nil
	}

	return session.FindPossibleAssetSymbols()
}

func defaultSyncSinceTime() time.Time {
	return time.Now().AddDate(0, -6, 0)
}
