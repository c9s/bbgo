package bbgo

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadExecutionFeedConfig(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "bbgo.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
sessions:
  binance:
    exchange: binance
    executionFeed:
      enabled: true
      pollInterval: 30s
      lookback: 5m
      activeSymbolTTL: 1h
      reconcileInterval: 15s
      watchSymbols: [BTCUSDT, ETHUSDT]
      filter:
        clientOrderIDPrefix: bot-
`), 0o600))

	config, err := Load(configFile, false)
	require.NoError(t, err)

	session := config.Sessions["binance"]
	require.NotNil(t, session)
	feed := session.ExecutionFeedConfig
	require.NotNil(t, feed)
	assert.True(t, feed.Enabled)
	assert.Equal(t, 30*time.Second, time.Duration(feed.PollInterval))
	assert.Equal(t, 5*time.Minute, time.Duration(feed.Lookback))
	assert.Equal(t, time.Hour, time.Duration(feed.ActiveSymbolTTL))
	assert.Equal(t, 15*time.Second, time.Duration(feed.ReconcileInterval))
	assert.Equal(t, "bot-", feed.Filter.ClientOrderIDPrefix)
	assert.Equal(t, []string{"BTCUSDT", "ETHUSDT"}, feed.WatchSymbols)
	assert.Zero(t, feed.MaxBackfill, "unset durations take the defaults at construction")
}
