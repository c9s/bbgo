package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	log "github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/marketdata/sources/binancecsv"
)

// marketDataCacheDir resolves the archive cache directory: the configured one
// with a leading ~ expanded, or ~/.bbgo/marketdata.
func marketDataCacheDir(configured string) (string, error) {
	if configured == "" {
		configured = "~/.bbgo/marketdata"
	}

	if configured == "~" || strings.HasPrefix(configured, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		configured = filepath.Join(home, strings.TrimPrefix(configured, "~"))
	}

	return configured, nil
}

// backtestDataSourceConfigs returns the market data sources a backtest reads
// instead of the database, or nil when it reads the database.
//
// backtest.dataSources selects them. --csv, the legacy flag, uses them too;
// without them it translates the deprecated backtest.csvConfig into the
// equivalent Binance archive source, since the local CSV files that path used
// to read were written by a downloader that no longer exists.
const (
	// legacyDefaultGranularity is the granularity csvConfig defaulted to.
	legacyDefaultGranularity = "trade"

	// binanceCSVParamMarket is the market parameter of a binanceCsv source.
	binanceCSVParamMarket = "market"
)

func backtestDataSourceConfigs(bt *bbgo.Backtest, modeCsv bool) ([]marketdata.SourceConfig, error) {
	if len(bt.DataSources) > 0 {
		if modeCsv && bt.CsvSource != nil { //nolint:staticcheck // --csv still reads the deprecated csvConfig
			log.Warn("--csv: backtest.csvConfig is ignored, backtest.dataSources is used instead")
		}
		return bt.DataSources, nil
	}

	if !modeCsv {
		return nil, nil
	}

	if bt.CsvSource == nil { //nolint:staticcheck // --csv still reads the deprecated csvConfig
		return nil, fmt.Errorf("--csv needs backtest.dataSources in the config, " +
			"for example a binanceCsv source; see config/marketdata.yaml and `bbgo marketdata --help`")
	}

	legacyMarket := string(bt.CsvSource.Market) //nolint:staticcheck // --csv still reads the deprecated csvConfig
	if legacyMarket == "" {
		legacyMarket = "spot"
	}

	// the legacy config says "futures", which the archive source spells "um"
	market, err := binancecsv.ParseMarket(legacyMarket)
	if err != nil {
		return nil, fmt.Errorf("--csv: backtest.csvConfig: %w", err)
	}

	granularity := string(bt.CsvSource.Granularity) //nolint:staticcheck // --csv still reads the deprecated csvConfig
	if granularity == "" {
		granularity = legacyDefaultGranularity
	}

	log.Warnf("--csv with backtest.csvConfig is deprecated: replaying the %s klines of the Binance public archives "+
		"(data.binance.vision) instead of klines aggregated from local %s files. "+
		"Declare backtest.dataSources to choose the source explicitly.",
		legacyMarket, granularity)

	return []marketdata.SourceConfig{{
		Type: marketdata.SourceTypeBinanceCSV,
		Name: "csv",
		Params: map[string]any{
			binanceCSVParamMarket: string(market),
			"datasets":            []string{"klines"},
			"symbols":             bt.Symbols,
		},
	}}, nil
}
