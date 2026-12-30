package cmd

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/fatih/color"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/c9s/bbgo/pkg/accounting/pnl"
	"github.com/c9s/bbgo/pkg/backtest"
	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/cmd/cmdutil"
	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/data/tsv"
	"github.com/c9s/bbgo/pkg/dynamic"
	"github.com/c9s/bbgo/pkg/exchange"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/marketdata/registry"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/strategy/common"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/util"
)

func init() {
	// Deprecated: backtest.dataSources in the config selects the market data
	// sources. --csv reads them too, or translates the deprecated
	// backtest.csvConfig into the equivalent Binance archive source.
	BacktestCmd.Flags().Bool("csv", false,
		"deprecated: read backtest.dataSources (or the legacy backtest.csvConfig) instead of the database")
	BacktestCmd.Flags().Bool("sync", false, "sync backtest data")
	BacktestCmd.Flags().Bool("sync-only", false, "sync backtest data only, do not run backtest")
	BacktestCmd.Flags().String("sync-from", "", "sync backtest data from the given time, which will override the time range in the backtest config")
	BacktestCmd.Flags().String("sync-exchange", "", "specify only one exchange to sync backtest data")
	BacktestCmd.Flags().String("session", "", "specify only one exchange session to run backtest")

	BacktestCmd.Flags().Bool("verify", false, "verify the kline back-test data")

	BacktestCmd.Flags().Bool("base-asset-baseline", false, "use base asset performance as the competitive baseline performance")
	BacktestCmd.Flags().CountP("verbose", "v", "verbose level")
	BacktestCmd.Flags().Bool("force", false, "force execution without confirm")
	BacktestCmd.Flags().String("output", "", "the report output directory")
	BacktestCmd.Flags().Bool("subdir", false, "generate report in the sub-directory of the output directory")
	RootCmd.AddCommand(BacktestCmd)
}

var BacktestCmd = &cobra.Command{
	Use:          "backtest",
	Short:        "run backtest with strategies",
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		verboseCnt, err := cmd.Flags().GetCount("verbose")
		if err != nil {
			return err
		}

		if viper.GetBool("debug") {
			verboseCnt = 2
		}

		configFile, err := cmd.Flags().GetString("config")
		if err != nil {
			return err
		}

		if len(configFile) == 0 {
			return errors.New("--config option is required")
		}

		wantBaseAssetBaseline, err := cmd.Flags().GetBool("base-asset-baseline")
		if err != nil {
			return err
		}

		modeCsv, err := cmd.Flags().GetBool("csv")
		if err != nil {
			return err
		}

		wantSync, err := cmd.Flags().GetBool("sync")
		if err != nil {
			return err
		}

		syncExchangeName, err := cmd.Flags().GetString("sync-exchange")
		if err != nil {
			return err
		}

		sessionName, err := cmd.Flags().GetString("session")
		if err != nil {
			return err
		}

		force, err := cmd.Flags().GetBool("force")
		if err != nil {
			return err
		}

		outputDirectory, err := cmd.Flags().GetString("output")
		if err != nil {
			return err
		}

		generatingReport := len(outputDirectory) > 0

		reportFileInSubDir, err := cmd.Flags().GetBool("subdir")
		if err != nil {
			return err
		}

		syncOnly, err := cmd.Flags().GetBool("sync-only")
		if err != nil {
			return err
		}

		syncFromDateStr, err := cmd.Flags().GetString("sync-from")
		if err != nil {
			return err
		}

		shouldVerify, err := cmd.Flags().GetBool("verify")
		if err != nil {
			return err
		}

		userConfig, err := bbgo.Load(configFile, true)
		if err != nil {
			return err
		}

		if userConfig.Backtest == nil {
			return errors.New("backtest config is not defined")
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		dataSourceConfigs, err := backtestDataSourceConfigs(userConfig.Backtest, modeCsv)
		if err != nil {
			return err
		}

		var now = time.Now().Local()
		var startTime, endTime time.Time

		startTime = userConfig.Backtest.StartTime.Time().Local()

		// set default start time to the past 6 months
		// userConfig.Backtest.StartTime = now.AddDate(0, -6, 0).Format("2006-01-02")
		if userConfig.Backtest.EndTime != nil {
			endTime = userConfig.Backtest.EndTime.Time().Local()
		} else if len(dataSourceConfigs) > 0 {
			// archives are published per completed UTC day: today's does not
			// exist yet, so the default end is the last completed day
			endTime = defaultDataSourceEndTime(now)
		} else {
			endTime = now
		}

		// ensure that we're using local time
		startTime = startTime.Local()
		endTime = endTime.Local()

		log.Infof("starting backtest with startTime %s", startTime.Format(time.RFC3339))

		environ := bbgo.NewEnvironment()

		var backtestService service.BackTestable
		// sourceService is set when the klines come from backtest.dataSources
		// instead of the database
		var sourceService *backtest.SourceBackTestable
		if len(dataSourceConfigs) > 0 {
			cacheDir, err := marketDataCacheDir(userConfig.Backtest.CacheDir)
			if err != nil {
				return err
			}

			sources, err := registry.NewAll(ctx, dataSourceConfigs, registry.Options{CacheDir: cacheDir})
			if err != nil {
				return err
			}
			defer registry.CloseAll(sources)

			// No database is needed to read the data sources, and nothing of
			// the config's environment is set up, as on the database path. In
			// particular not its persistence: the strategies would sync their
			// simulated state over the state the live bot saved under the same
			// instance ID.
			sourceService = backtest.NewSourceBackTestable(ctx, sources, endTime)
			backtestService = sourceService
		} else {
			if err := bbgo.BootstrapBacktestEnvironment(ctx, environ); err != nil {
				return err
			}

			if environ.DatabaseService == nil {
				return errors.New("database service is not enabled, please check your environment variables DB_DRIVER and DB_DSN, " +
					"or declare backtest.dataSources to read market data without a database")
			}
			backtestService = service.NewBacktestService(environ.DatabaseService.DB)
		}
		environ.BacktestService = backtestService
		bbgo.SetBackTesting(backtestService)

		if len(sessionName) > 0 {
			userConfig.Backtest.Sessions = []string{sessionName}
		} else if len(syncExchangeName) > 0 {
			userConfig.Backtest.Sessions = []string{syncExchangeName}
		} else if len(userConfig.Backtest.Sessions) == 0 {
			sessions, err := defaultBacktestSessions(sourceService)
			if err != nil {
				return err
			}
			userConfig.Backtest.Sessions = sessions
		}

		var sourceExchanges = make(map[types.ExchangeName]types.Exchange)
		for _, name := range userConfig.Backtest.Sessions {
			exName, err := types.ValidExchangeName(name)
			if err != nil {
				return err
			}

			publicExchange, err := exchange.NewPublic(exName)
			if err != nil {
				return err
			}
			sourceExchanges[exName] = publicExchange

			// Set exchange to use futures
			if e, ok := userConfig.Sessions[exName.String()]; ok && e.Futures {
				futuresExchange, ok := publicExchange.(types.FuturesExchange)
				if !ok {
					return fmt.Errorf("exchange %s does not support futures", publicExchange.Name())
				}

				futuresExchange.UseFutures()
			}
		}

		var syncFromTime time.Time

		// user can override the sync from time if the option is given
		if len(syncFromDateStr) > 0 {
			syncFromTime, err = time.Parse(types.DateFormat, syncFromDateStr)
			if err != nil {
				return err
			}

			if syncFromTime.After(startTime) {
				return fmt.Errorf("sync-from time %s can not be latter than the backtest start time %s", syncFromTime, startTime)
			}

			syncFromTime = syncFromTime.Local()
		} else {
			// we need at least 1 month backward data for EMA and last prices
			syncFromTime = startTime.AddDate(0, -1, 0)
			log.Infof("adjusted sync start time %s to %s for backward market data", startTime, syncFromTime)
		}

		if wantSync {
			log.Infof("starting synchronization: %v", userConfig.Backtest.Symbols)
			if err := sync(ctx, userConfig, backtestService, sourceExchanges, syncFromTime, endTime); err != nil {
				return err
			}
			log.Info("synchronization done")

			if shouldVerify {
				err := verify(userConfig, backtestService, sourceExchanges, syncFromTime, endTime)
				if err != nil {
					return err
				}
			}

			if syncOnly {
				return nil
			}
		}

		if userConfig.Backtest.RecordTrades && environ.TradeService == nil {
			return errors.New("backtest.recordTrades needs a database, which backtest.dataSources does not use")
		}

		if userConfig.Backtest.RecordTrades {
			log.Warn("!!! Trade recording is enabled for back-testing !!!")
			log.Warn("!!! To run back-testing, you should use an isolated database for storing back-testing trades !!!")
			log.Warn("!!! The trade record in the current database WILL ALL BE DELETED BEFORE THIS BACK-TESTING !!!")
			if !force {
				if !confirmation("Are you sure to continue?") {
					return nil
				}
			}

			if err := environ.TradeService.DeleteAll(); err != nil {
				return err
			}
		}

		if verboseCnt == 2 {
			log.SetLevel(log.DebugLevel)
		} else if verboseCnt > 0 {
			log.SetLevel(log.InfoLevel)
		} else {
			// default mode, disable strategy logging and order executor logging
			log.SetLevel(log.ErrorLevel)
		}

		environ.SetStartTime(startTime)

		// exchangeNameStr is the session name.
		for name, sourceExchange := range sourceExchanges {
			backtestExchange, err := backtest.NewExchange(sourceExchange.Name(), sourceExchange, backtestService, userConfig.Backtest)
			if err != nil {
				return errors.Wrap(err, "failed to create backtest exchange")
			}

			if sourceService != nil {
				market := marketdata.MarketOf(false)
				if cfg := userConfig.Sessions[name.String()]; cfg != nil {
					market = marketdata.MarketOf(cfg.Futures)
				}
				src, err := sourceService.SourceFor(sourceExchange.Name(), market)
				if err != nil {
					return err
				}
				backtestExchange.SetMarketDataSource(src)
			}
			session := environ.AddExchange(name.String(), backtestExchange)
			exchangeFromConfig := userConfig.Sessions[name.String()]
			if exchangeFromConfig != nil {
				session.UseHeikinAshi = exchangeFromConfig.UseHeikinAshi
				session.Futures = exchangeFromConfig.Futures
			}
		}

		if err := environ.Init(ctx); err != nil {
			return err
		}

		var allFilledOrders []types.Order
		for _, session := range environ.Sessions() {
			userDataStream := session.UserDataStream.(types.StandardStreamEmitter)
			backtestEx := session.Exchange.(*backtest.Exchange)
			backtestEx.MarketDataStream = session.MarketDataStream.(types.StandardStreamEmitter)
			backtestEx.BindUserData(userDataStream)
			if err := backtestEx.Prepare(userConfig); err != nil {
				log.WithError(err).Warn("failed to prepare backtest exchange")
			}
			// Since we have prepared the exchanges with historical data, there might be some orders got filled when the strategies are run.
			// We need to register the order update callback before the `trader.Run`, or else there might be missed filled orders.
			session.UserDataStream.OnOrderUpdate(func(order types.Order) {
				if order.Status == types.OrderStatusFilled {
					allFilledOrders = append(allFilledOrders, order)
				}
			})
		}

		trader := bbgo.NewTrader(environ)
		if verboseCnt == 0 {
			trader.DisableLogging()
		}

		if err := trader.Configure(userConfig); err != nil {
			return err
		}

		if err := trader.Initialize(ctx); err != nil {
			return err
		}

		if err := trader.Run(ctx); err != nil {
			return err
		}

		allKLineIntervals, requiredInterval, backTestIntervals := backtest.CollectSubscriptionIntervals(environ)
		exchangeSources, err := backtest.InitializeExchangeSources(environ.Sessions(),
			startTime, endTime,
			userConfig.Backtest.Symbols,
			requiredInterval, backTestIntervals...)
		if err != nil {
			return err
		}

		var kLineHandlers []func(k types.KLine, exSource *backtest.ExchangeDataSource)
		var manifests backtest.Manifests
		var runID = userConfig.GetSignature() + "_" + uuid.NewString()
		var reportDir = outputDirectory
		var sessionTradeStats = make(map[string]map[string]*types.TradeStats)

		// for each exchange session, iterate the positions and
		// allocate trade collector to calculate the tradeStats
		var tradeCollectorList []*core.TradeCollector
		for _, exSource := range exchangeSources {
			sessionName := exSource.Session.Name
			tradeStatsMap := make(map[string]*types.TradeStats)
			for usedSymbol := range exSource.Session.Positions() {
				market, _ := exSource.Session.Market(usedSymbol)
				position := types.NewPositionFromMarket(market)
				orderStore := core.NewOrderStore(usedSymbol)
				orderStore.AddOrderUpdate = true
				tradeCollector := core.NewTradeCollector(usedSymbol, position, orderStore)

				tradeStats := types.NewTradeStats(usedSymbol)
				tradeStats.SetIntervalProfitCollector(types.NewIntervalProfitCollector(types.Interval1d, startTime))
				tradeCollector.OnProfit(func(trade types.Trade, profit *types.Profit) {
					if profit == nil {
						return
					}
					tradeStats.Add(profit)
				})
				tradeStatsMap[usedSymbol] = tradeStats

				orderStore.BindStream(exSource.Session.UserDataStream)
				tradeCollector.BindStream(exSource.Session.UserDataStream)
				tradeCollectorList = append(tradeCollectorList, tradeCollector)
			}
			sessionTradeStats[sessionName] = tradeStatsMap
		}

		kLineHandlers = append(kLineHandlers, func(k types.KLine, _ *backtest.ExchangeDataSource) {
			if k.Interval == types.Interval1d && k.Closed {
				for _, collector := range tradeCollectorList {
					collector.Process()
				}
			}
		})

		if generatingReport {
			if reportFileInSubDir {
				// reportDir = filepath.Join(reportDir, backtestSessionName)
				reportDir = filepath.Join(reportDir, runID)
			}
			if err := util.SafeMkdirAll(reportDir); err != nil {
				return err
			}

			startTimeStr := startTime.Format("20060102")
			endTimeStr := endTime.Format("20060102")
			kLineSubDir := strings.Join([]string{"klines", "_", startTimeStr, "-", endTimeStr}, "")
			kLineDataDir := filepath.Join(outputDirectory, "shared", kLineSubDir)
			if err := util.SafeMkdirAll(kLineDataDir); err != nil {
				return err
			}

			stateRecorder := backtest.NewStateRecorder(reportDir)
			err = trader.IterateStrategies(func(st types.StrategyID) error {
				return stateRecorder.Scan(st.(backtest.Instance))
			})
			if err != nil {
				return err
			}

			manifests = stateRecorder.Manifests()
			manifests, err = rewriteManifestPaths(manifests, reportDir)
			if err != nil {
				return err
			}

			// state snapshot
			kLineHandlers = append(kLineHandlers, func(k types.KLine, _ *backtest.ExchangeDataSource) {
				// snapshot per 1m
				if k.Interval == types.Interval1m && k.Closed {
					if _, err := stateRecorder.Snapshot(); err != nil {
						log.WithError(err).Errorf("state record failed to snapshot the strategy state")
					}
				}
			})

			dumper := backtest.NewKLineDumper(kLineDataDir)
			defer func() {
				if err := dumper.Close(); err != nil {
					log.WithError(err).Errorf("kline dumper can not close files")
				}
			}()

			kLineHandlers = append(kLineHandlers, func(k types.KLine, _ *backtest.ExchangeDataSource) {
				if err := dumper.Record(k); err != nil {
					log.WithError(err).Errorf("can not write kline to file")
				}
			})

			// equity curve recording -- record per 1h kline
			equityCurveTsv, err := tsv.NewWriterFile(filepath.Join(reportDir, "equity_curve.tsv"))
			if err != nil {
				return err
			}
			defer func() { _ = equityCurveTsv.Close() }()

			_ = equityCurveTsv.Write([]string{
				"time",
				"in_usd",
			})
			defer equityCurveTsv.Flush()

			kLineHandlers = append(kLineHandlers, func(k types.KLine, exSource *backtest.ExchangeDataSource) {
				if k.Interval != types.Interval1h {
					return
				}

				balances, err := exSource.Exchange.QueryAccountBalances(ctx)
				if err != nil {
					log.WithError(err).Errorf("query back-test account balance error")
				} else {
					assets := balances.Assets(exSource.Session.AllLastPrices(), k.EndTime.Time())
					_ = equityCurveTsv.Write([]string{
						k.EndTime.Time().Format(time.RFC1123),
						assets.InUSD().String(),
					})
				}
			})
		}

		for _, exK := range exchangeSources {
			exK.Callbacks = kLineHandlers
		}
		// The market data of every session is replayed through one merge, in
		// event time order across sessions. A feed error fails the run instead
		// of producing a report from truncated data. A signal stops the replay
		// early, and the report covers what was replayed until then.
		err = replayUntilSignal(ctx,
			func(ctx context.Context) error {
				return backtest.RunExchangeSources(ctx, exchangeSources, requiredInterval)
			},
			func(ctx context.Context) {
				cmdutil.WaitForSignal(ctx, syscall.SIGINT, syscall.SIGTERM)
			},
		)
		if err != nil {
			return err
		}

		log.Infof("shutting down trader...")

		gracefulShutdownPeriod := 30 * time.Second
		shtCtx, cancelShutdown := context.WithTimeout(bbgo.NewTodoContextWithExistingIsolation(ctx), gracefulShutdownPeriod)
		bbgo.Shutdown(shtCtx)
		cancelShutdown()

		// put the logger back to print the pnl
		log.SetLevel(log.InfoLevel)

		// aggregate total balances
		initTotalBalances := types.BalanceMap{}
		finalTotalBalances := types.BalanceMap{}
		var sessionNames []string
		for _, session := range environ.Sessions() {
			sessionNames = append(sessionNames, session.Name)
			accountConfig := userConfig.Backtest.GetAccount(session.Name)
			initBalances := accountConfig.Balances.BalanceMap()
			initTotalBalances = initTotalBalances.Add(initBalances)

			finalBalances := session.GetAccount().Balances()
			finalTotalBalances = finalTotalBalances.Add(finalBalances)
		}

		summaryReport := &backtest.SummaryReport{
			StartTime:            startTime,
			EndTime:              endTime,
			Sessions:             sessionNames,
			InitialTotalBalances: initTotalBalances,
			FinalTotalBalances:   finalTotalBalances,
			Manifests:            manifests,
			Symbols:              nil,
		}

		for interval := range allKLineIntervals {
			summaryReport.Intervals = append(summaryReport.Intervals, interval)
		}

		var allTrades []types.Trade
		for _, session := range environ.Sessions() {
			for symbol, trades := range session.Trades {
				if len(trades.Trades) == 0 {
					log.Warnf("session has no %s trades", symbol)
					continue
				}
				allTrades = append(allTrades, trades.Trades...)

				tradeStats := sessionTradeStats[session.Name][symbol]
				symbolReport, err := createSymbolReport(userConfig, session, symbol, trades.Copy(), tradeStats)
				if err != nil {
					return err
				}

				summaryReport.Symbols = append(summaryReport.Symbols, symbol)
				summaryReport.SymbolReports = append(summaryReport.SymbolReports, *symbolReport)
				summaryReport.TotalProfit = summaryReport.TotalProfit.Add(symbolReport.PnL.Profit)
				summaryReport.TotalNetProfit = summaryReport.TotalNetProfit.Add(symbolReport.PnL.NetProfit)
				summaryReport.TotalUnrealizedProfit = symbolReport.PnL.UnrealizedProfit
				summaryReport.InitialEquityValue = summaryReport.InitialEquityValue.Add(symbolReport.InitialEquityValue())
				summaryReport.FinalEquityValue = summaryReport.FinalEquityValue.Add(symbolReport.FinalEquityValue())
				summaryReport.TotalGrossProfit = summaryReport.TotalGrossProfit.Add(symbolReport.PnL.GrossProfit)
				summaryReport.TotalGrossLoss = summaryReport.TotalGrossLoss.Add(symbolReport.PnL.GrossLoss)

				// write report to a file
				if generatingReport {
					reportFileName := fmt.Sprintf("symbol_report_%s_%s.json", session.Name, symbol)
					if err := util.WriteJsonFile(filepath.Join(reportDir, reportFileName), &symbolReport); err != nil {
						return err
					}
				}
			}
		}

		if generatingReport {
			summaryReportFile := filepath.Join(reportDir, "summary.json")

			// output summary report filepath to stdout, so that our optimizer can read from it
			fmt.Println(summaryReportFile)

			if err := util.WriteJsonFile(summaryReportFile, summaryReport); err != nil {
				return errors.Wrapf(err, "can not write summary report json file: %s", summaryReportFile)
			}

			configJsonFile := filepath.Join(reportDir, "config.json")
			if err := util.WriteJsonFile(configJsonFile, userConfig); err != nil {
				return errors.Wrapf(err, "can not write config json file: %s", configJsonFile)
			}

			// write filled orders
			if len(allFilledOrders) > 0 {
				slices.SortFunc(allFilledOrders, func(a, b types.Order) int {
					return a.UpdateTime.Time().Compare(b.UpdateTime.Time())
				})

				orderTsvFile := filepath.Join(reportDir, "orders.tsv")
				ordersTsv, err := tsv.NewWriterFile(orderTsvFile)
				if err != nil {
					return errors.Wrapf(err, "can not create orders tsv file: %s", orderTsvFile)
				}
				defer func() { _ = ordersTsv.Close() }()

				_ = ordersTsv.Write(types.Order{}.CsvHeader())
				for _, order := range allFilledOrders {
					for _, record := range order.CsvRecords() {
						_ = ordersTsv.Write(record)
					}
				}
			}

			if len(allTrades) > 0 {
				// sort all trades by time
				slices.SortFunc(allTrades, func(a, b types.Trade) int {
					return a.Time.Time().Compare(b.Time.Time())
				})

				// write trades to trades.tsv
				tradesTsvFile := filepath.Join(reportDir, "trades.tsv")
				tradesTsv, err := tsv.NewWriterFile(tradesTsvFile)
				defer func() { _ = tradesTsv.Close() }()
				if err != nil {
					return errors.Wrapf(err, "can not create trades tsv file: %s", tradesTsvFile)
				}

				_ = tradesTsv.Write(types.Trade{}.CsvHeader())
				for _, trade := range allTrades {
					for _, record := range trade.CsvRecords() {
						_ = tradesTsv.Write(record)
					}
				}
			}

			// write strategy stats if strategies implement StrategyTabularStats or StrategyJsonStats
			if err := writeStrategyStats(trader, reportDir); err != nil {
				return fmt.Errorf("error writing strategy stats: %w", err)
			}

			// append report index
			if reportFileInSubDir {
				if err := backtest.AddReportIndexRun(outputDirectory, backtest.Run{
					ID:     runID,
					Config: userConfig,
					Time:   time.Now(),
				}); err != nil {
					return err
				}
			}
		} else {
			color.Green("BACK-TEST REPORT")
			color.Green("===============================================\n")
			color.Green("START TIME: %s\n", startTime.Format(time.RFC1123))
			color.Green("END TIME: %s\n", endTime.Format(time.RFC1123))
			color.Green("INITIAL TOTAL BALANCE: %v\n", initTotalBalances)
			color.Green("FINAL TOTAL BALANCE: %v\n", finalTotalBalances)
			for _, symbolReport := range summaryReport.SymbolReports {
				symbolReport.Print(wantBaseAssetBaseline)
			}
		}

		return nil
	},
}

/*
func createSymbolReport(

	userConfig *bbgo.Config, session *bbgo.ExchangeSession, symbol string, trades []types.Trade,
	intervalProfit *types.IntervalProfitCollector,
	profitFactor, winningRatio fixedpoint.Value,

) (
*/
func createSymbolReport(
	userConfig *bbgo.Config, session *bbgo.ExchangeSession, symbol string, trades []types.Trade,
	tradeStats *types.TradeStats,
) (*backtest.SessionSymbolReport, error) {
	intervalProfit := tradeStats.IntervalProfits[types.Interval1d]

	backtestExchange, ok := session.Exchange.(*backtest.Exchange)
	if !ok {
		return nil, fmt.Errorf("unexpected error, exchange instance is not a backtest exchange")
	}

	market, ok := session.Market(symbol)
	if !ok {
		return nil, fmt.Errorf("market not found: %s, %s", symbol, session.Exchange.Name())
	}
	tStart, tEnd := trades[0].Time, trades[len(trades)-1].Time

	periodStart := tStart.Time()
	periodEnd := tEnd.Time()
	period := periodEnd.Sub(periodStart)

	startPrice, ok := session.StartPrice(symbol)
	if !ok {
		return nil, fmt.Errorf("start price not found: %s, %s. run --sync first", symbol, session.Exchange.Name())
	}

	lastPrice, ok := session.LastPrice(symbol)
	if !ok {
		return nil, fmt.Errorf("last price not found: %s, %s", symbol, session.Exchange.Name())
	}

	calculator := &pnl.AverageCostCalculator{
		TradingFeeCurrency: backtestExchange.PlatformFeeCurrency(),
		Market:             market,
	}

	report := calculator.Calculate(symbol, trades, lastPrice)
	accountConfig := userConfig.Backtest.GetAccount(session.Exchange.Name().String())
	initBalances := accountConfig.Balances.BalanceMap()
	finalBalances := session.GetAccount().Balances()
	maxProfit := n(intervalProfit.Profits.Max())
	maxLoss := n(intervalProfit.Profits.Min())
	drawdown := types.Drawdown(intervalProfit.Profits)
	maxDrawdown := drawdown.Max()
	avgDrawdown := drawdown.Average()
	roundTurnCount := n(float64(tradeStats.NumOfProfitTrade + tradeStats.NumOfLossTrade))
	roundTurnLength := n(float64(intervalProfit.Profits.Length()))
	winningCount := n(float64(tradeStats.NumOfProfitTrade))
	loosingCount := n(float64(tradeStats.NumOfLossTrade))
	avgProfit := tradeStats.GrossProfit.Div(n(types.NNZ(float64(tradeStats.NumOfProfitTrade), 1)))
	avgLoss := tradeStats.GrossLoss.Div(n(types.NNZ(float64(tradeStats.NumOfLossTrade), 1)))

	winningPct := winningCount.Div(roundTurnCount)
	// losingPct := fixedpoint.One.Sub(winningPct)

	sharpeRatio := n(intervalProfit.GetSharpe())
	sortinoRatio := n(intervalProfit.GetSortino())
	annVolHis := n(types.AnnualHistoricVolatility(intervalProfit.Profits))
	totalTimeInMarketSec, avgHoldSec := intervalProfit.GetTimeInMarket()
	statn, stdErr := types.StatN(intervalProfit.Profits)
	symbolReport := backtest.SessionSymbolReport{
		Exchange:                 session.Exchange.Name(),
		Symbol:                   symbol,
		Market:                   market,
		LastPrice:                lastPrice,
		StartPrice:               startPrice,
		InitialBalances:          initBalances,
		FinalBalances:            finalBalances,
		TradeCount:               len(trades),
		GrossLoss:                tradeStats.GrossLoss,
		GrossProfit:              tradeStats.GrossProfit,
		WinningCount:             tradeStats.NumOfProfitTrade,
		LosingCount:              tradeStats.NumOfLossTrade,
		RoundTurnCount:           roundTurnCount.Int(),
		WinningRatio:             tradeStats.WinningRatio,
		PercentProfitable:        winningPct,
		ProfitFactor:             tradeStats.ProfitFactor,
		MaxDrawdown:              n(maxDrawdown),
		AverageDrawdown:          n(avgDrawdown),
		MaxProfit:                maxProfit,
		MaxLoss:                  maxLoss,
		MaxLossStreak:            tradeStats.MaximumConsecutiveLosses,
		TotalTimeInMarketSec:     totalTimeInMarketSec,
		AvgHoldSec:               avgHoldSec,
		AvgProfit:                avgProfit,
		AvgLoss:                  avgLoss,
		AvgNetProfit:             tradeStats.TotalNetProfit.Div(roundTurnLength),
		TotalNetProfit:           tradeStats.TotalNetProfit,
		AnnualHistoricVolatility: annVolHis,
		PnL:                      report,
		PRR:                      types.PRR(tradeStats.GrossProfit, tradeStats.GrossLoss, winningCount, loosingCount),
		Kelly:                    types.KellyCriterion(tradeStats.ProfitFactor, winningPct),
		OptimalF:                 types.OptimalF(intervalProfit.Profits),
		StatN:                    statn,
		StdErr:                   stdErr,
		Sharpe:                   sharpeRatio,
		Sortino:                  sortinoRatio,
	}

	cagr := types.NN(
		types.CAGR(
			symbolReport.InitialEquityValue().Float64(),
			symbolReport.FinalEquityValue().Float64(),
			int(period.Hours())/24,
		), 0)

	symbolReport.CAGR = n(cagr)
	symbolReport.Calmar = n(types.CalmarRatio(cagr, maxDrawdown))
	symbolReport.Sterling = n(types.SterlingRatio(cagr, avgDrawdown))
	symbolReport.Burke = n(types.BurkeRatio(cagr, drawdown.AverageSquared()))

	for _, s := range session.Subscriptions {
		symbolReport.Subscriptions = append(symbolReport.Subscriptions, s)
	}

	sessionKLineIntervals := map[types.Interval]struct{}{}
	for _, sub := range session.Subscriptions {
		if sub.Channel == types.KLineChannel {
			sessionKLineIntervals[sub.Options.Interval] = struct{}{}
		}
	}

	for interval := range sessionKLineIntervals {
		symbolReport.Intervals = append(symbolReport.Intervals, interval)
	}

	return &symbolReport, nil
}

func n(v float64) fixedpoint.Value {
	return fixedpoint.NewFromFloat(v)
}

func verify(
	userConfig *bbgo.Config, backtestService service.BackTestable,
	sourceExchanges map[types.ExchangeName]types.Exchange, startTime, endTime time.Time,
) error {
	for _, sourceExchange := range sourceExchanges {
		err := backtestService.Verify(sourceExchange, userConfig.Backtest.Symbols, startTime, endTime)
		if err != nil {
			return err
		}
	}

	return nil
}

func confirmation(s string) bool {
	reader := bufio.NewReader(os.Stdin)
	for {
		fmt.Printf("%s [y/N]: ", s)

		response, err := reader.ReadString('\n')
		if err != nil {
			log.Fatal(err)
		}

		response = strings.ToLower(strings.TrimSpace(response))

		if response == "y" || response == "yes" {
			return true
		} else if response == "n" || response == "no" {
			return false
		} else {
			return false
		}
	}
}

func getExchangeIntervals(ex types.Exchange) types.IntervalMap {
	exCustom, ok := ex.(types.CustomIntervalProvider)
	if ok {
		return exCustom.SupportedInterval()
	}
	return types.SupportedIntervals
}

func sync(
	ctx context.Context, userConfig *bbgo.Config, backtestService service.BackTestable,
	sourceExchanges map[types.ExchangeName]types.Exchange, syncFrom, syncTo time.Time,
) error {
	for _, symbol := range userConfig.Backtest.Symbols {
		for _, sourceExchange := range sourceExchanges {
			var supportIntervals = getExchangeIntervals(sourceExchange)

			if !userConfig.Backtest.SyncSecKLines {
				delete(supportIntervals, types.Interval1s)
			}

			// sort intervals
			var intervals = supportIntervals.Slice()
			intervals.Sort()

			if err := backtestService.Sync(ctx, sourceExchange, symbol, intervals, syncFrom, syncTo); err != nil {
				return err
			}
		}
	}
	return nil
}

func rewriteManifestPaths(manifests backtest.Manifests, basePath string) (backtest.Manifests, error) {
	var filterManifests = backtest.Manifests{}
	for k, m := range manifests {
		p, err := filepath.Rel(basePath, m)
		if err != nil {
			return nil, err
		}
		filterManifests[k] = p
	}
	return filterManifests, nil
}

func writeStrategyStats(trader *bbgo.Trader, reportDir string) error {
	err := trader.IterateStrategies(func(strategy types.StrategyID) error {
		strategyID := dynamic.CallID(strategy)
		if len(strategyID) == 0 {
			return nil
		}

		strategyDir := filepath.Join(reportDir, strategyID)
		if err := os.MkdirAll(strategyDir, 0755); err != nil {
			log.WithError(err).Warnf("failed to create strategy directory, skip writing summary: %s", strategyDir)
			return nil
		}

		if tabularStatsStrategy, ok := strategy.(common.StrategySummarizer); ok {
			statsMap, jsonMap := tabularStatsStrategy.SummaryStats()
			for statsName, stats := range statsMap {
				fileName := strings.ReplaceAll(statsName, " ", "_") + ".tsv"
				filePath := filepath.Join(strategyDir, fileName)

				tsvWriter, err := tsv.NewWriterFile(filePath)
				if err != nil {
					log.WithError(err).Warnf("failed to create tabular stats file: %s", filePath)
					continue
				}

				_ = tsvWriter.Write(stats.SummaryHeader())
				for _, record := range stats.SummaryRecords() {
					_ = tsvWriter.Write(record)
				}
				_ = tsvWriter.Close()

				log.Infof("wrote strategy tabular stats to %s", filePath)
			}

			for statsName, stats := range jsonMap {
				fileName := strings.ReplaceAll(statsName, " ", "_") + ".json"
				filePath := filepath.Join(strategyDir, fileName)

				if err := util.WriteJsonFile(filePath, stats); err != nil {
					log.WithError(err).Warnf("failed to write strategy json stats file: %s", filePath)
					continue
				}

				log.Infof("wrote strategy json stats to %s", filePath)
			}
		}

		return nil
	})

	return err
}

// replayUntilSignal runs replay until it finishes or waitForSignal returns,
// whichever comes first, and returns only once replay has returned: the
// shutdown and the report read the state that replay mutates. waitForSignal
// must return when its context is done, which happens when replay finishes.
//
// A signal ends the run early by the user's choice, so the context.Canceled
// that replay returns then is not an error; any other error of replay is.
func replayUntilSignal(
	ctx context.Context, replay func(ctx context.Context) error, waitForSignal func(ctx context.Context),
) error {
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	errC := make(chan error, 1)
	go func() {
		defer cancelRun()
		errC <- replay(runCtx)
	}()

	waitForSignal(runCtx)
	cancelRun()

	if err := <-errC; err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
