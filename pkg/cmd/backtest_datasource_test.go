package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/datasource/csvsource" //nolint:staticcheck // the deprecated csvConfig is what --csv translates
	"github.com/c9s/bbgo/pkg/marketdata"
	"github.com/c9s/bbgo/pkg/marketdata/registry"
	"github.com/c9s/bbgo/pkg/marketdata/sources/binancecsv"
	"github.com/c9s/bbgo/pkg/types"
)

func TestMarketDataCacheDir(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)

	for _, tc := range []struct {
		configured, want string
	}{
		{"", filepath.Join(home, ".bbgo", "marketdata")},
		{"~/.bbgo/marketdata", filepath.Join(home, ".bbgo", "marketdata")},
		{"~", home},
		{"/var/cache/bbgo", "/var/cache/bbgo"},
		{"relative/cache", "relative/cache"},
		// only a leading ~/ is a home directory
		{"~other/cache", "~other/cache"},
	} {
		got, err := marketDataCacheDir(tc.configured)
		require.NoError(t, err)
		require.Equal(t, tc.want, got, "configured %q", tc.configured)
	}
}

//nolint:staticcheck // the deprecated csvConfig is what --csv translates
func TestBacktestDataSourceConfigs(t *testing.T) {
	dataSources := []marketdata.SourceConfig{{
		Type:   marketdata.SourceTypeBinanceCSV,
		Params: map[string]any{"market": "um", "datasets": []string{"klines"}},
	}}
	csvConfig := &csvsource.CsvConfig{Market: csvsource.FUTURES, Granularity: csvsource.AGGTRADES}

	t.Run("the database by default", func(t *testing.T) {
		cfgs, err := backtestDataSourceConfigs(&bbgo.Backtest{}, false)
		require.NoError(t, err)
		require.Nil(t, cfgs)
	})

	t.Run("dataSources select the sources", func(t *testing.T) {
		for _, modeCsv := range []bool{false, true} {
			cfgs, err := backtestDataSourceConfigs(&bbgo.Backtest{DataSources: dataSources, CsvSource: csvConfig}, modeCsv)
			require.NoError(t, err)
			require.Equal(t, dataSources, cfgs)
		}
	})

	t.Run("--csv without any source configuration", func(t *testing.T) {
		_, err := backtestDataSourceConfigs(&bbgo.Backtest{}, true)
		require.ErrorContains(t, err, "backtest.dataSources")
	})

	t.Run("--csv translates the legacy csvConfig", func(t *testing.T) {
		bt := &bbgo.Backtest{CsvSource: csvConfig, Symbols: []string{"BTCUSDT", "ETHUSDT"}}
		cfgs, err := backtestDataSourceConfigs(bt, true)
		require.NoError(t, err)
		require.Len(t, cfgs, 1)

		// it builds, and serves the klines of the configured market
		src, err := registry.New(context.Background(), cfgs[0], registry.Options{CacheDir: t.TempDir()})
		require.NoError(t, err)

		var params binancecsv.Config
		require.NoError(t, cfgs[0].DecodeParams(&params))
		require.Equal(t, binancecsv.MarketUSDMFutures, mustParseMarket(t, string(params.Market)))
		require.Equal(t, []string{"klines"}, params.Datasets)
		require.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, params.Symbols)

		capability := src.Capabilities()
		require.Contains(t, capability.Exchanges, types.ExchangeBinance)
		require.Contains(t, capability.Channels, types.KLineChannel)
	})

	t.Run("--csv defaults the legacy market to spot", func(t *testing.T) {
		cfgs, err := backtestDataSourceConfigs(&bbgo.Backtest{CsvSource: &csvsource.CsvConfig{}}, true)
		require.NoError(t, err)
		var params binancecsv.Config
		require.NoError(t, cfgs[0].DecodeParams(&params))
		require.Equal(t, binancecsv.MarketSpot, mustParseMarket(t, string(params.Market)))
	})
}

func mustParseMarket(t *testing.T, s string) binancecsv.Market {
	t.Helper()
	m, err := binancecsv.ParseMarket(s)
	require.NoError(t, err)
	return m
}
