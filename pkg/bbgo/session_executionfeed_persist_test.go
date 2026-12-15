package bbgo

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gopkg.in/yaml.v3"

	"github.com/c9s/bbgo/pkg/core"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/service"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

func TestLoadExecutionFeedPersistenceConfig(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "bbgo.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
sessions:
  binance:
    exchange: binance
    executionFeed:
      enabled: true
      persistence:
        enabled: true
        bufferSize: 2000
        batchSize: 50
        flushInterval: 2s
        maxBackfill: 48h
        shutdownTimeout: 1m
`), 0o600))

	config, err := Load(configFile, false)
	require.NoError(t, err)

	p := config.Sessions["binance"].ExecutionFeedConfig.Persistence
	assert.True(t, p.Enabled)
	assert.Equal(t, 2000, p.BufferSize)
	assert.Equal(t, 50, p.BatchSize)
	assert.Equal(t, 2*time.Second, time.Duration(p.FlushInterval))
	assert.Equal(t, 48*time.Hour, time.Duration(p.MaxBackfill))
	assert.Equal(t, time.Minute, time.Duration(p.ShutdownTimeout))
}

// newPersistTestEnvironment returns an environment on an in-memory SQLite
// database with the migrations applied, and a session with an execution feed.
func newPersistTestEnvironment(t *testing.T) (*Environment, *ExchangeSession) {
	t.Helper()

	ctx := context.Background()
	db := service.NewDatabaseService("sqlite3", ":memory:")
	require.NoError(t, db.Connect())
	require.NoError(t, db.Upgrade(ctx))
	t.Cleanup(func() { _ = db.Close() })

	mockCtrl := gomock.NewController(t)
	mockEx := mocks.NewMockExchange(mockCtrl)
	mockEx.EXPECT().Name().Return(types.ExchangeBinance).AnyTimes()
	mockEx.EXPECT().NewStream().Return(&types.StandardStream{}).AnyTimes()

	session := NewExchangeSession("binance", mockEx)
	session.ExchangeName = types.ExchangeBinance
	session.executionFeed = core.NewExecutionFeed("binance", types.ExchangeBinance, nil, core.ExecutionFeedConfig{Enabled: true})

	environ := NewEnvironment()
	environ.DatabaseService = db
	environ.TradeService = &service.TradeService{DB: db.DB}
	environ.OrderService = &service.OrderService{DB: db.DB}
	environ.sessions = map[string]*ExchangeSession{session.Name: session}
	return environ, session
}

func persistTestTrade(id uint64) types.Trade {
	return types.Trade{
		ID:            id,
		OrderID:       id,
		Exchange:      types.ExchangeBinance,
		Symbol:        "BTCUSDT",
		Side:          types.SideTypeBuy,
		Price:         fixedpoint.NewFromInt(100),
		Quantity:      fixedpoint.One,
		QuoteQuantity: fixedpoint.NewFromInt(100),
		Time:          types.Time(time.Now()),
	}
}

func countTrades(t *testing.T, environ *Environment) int {
	var n int
	require.NoError(t, environ.DatabaseService.DB.Get(&n, "SELECT COUNT(*) FROM trades"))
	return n
}

func TestSession_ExecutionFeedPersistence(t *testing.T) {
	environ, session := newPersistTestEnvironment(t)
	session.enableExecutionFeedPersistence(context.Background(), environ, environ.Logger())
	require.True(t, session.ExecutionFeed().Persists())

	session.ExecutionFeed().HandleTrade(persistTestTrade(1), types.TradeSourceStream)
	require.NoError(t, session.CloseExecutionFeed(context.Background()))

	assert.Equal(t, 1, countTrades(t, environ))
}

func TestSession_ExecutionFeedPersistenceWithoutDatabase(t *testing.T) {
	environ, session := newPersistTestEnvironment(t)
	environ.DatabaseService = nil

	session.enableExecutionFeedPersistence(context.Background(), environ, environ.Logger())
	assert.False(t, session.ExecutionFeed().Persists())
	assert.NoError(t, session.CloseExecutionFeed(context.Background()))
}

func TestBindSync_SkipsStreamWritersWhenTheFeedPersists(t *testing.T) {
	syncConfig := &SyncConfig{}
	require.NoError(t, yaml.Unmarshal([]byte(`userDataStream: {trades: true, filledOrders: true}`), syncConfig))

	t.Run("feed persists", func(t *testing.T) {
		environ, session := newPersistTestEnvironment(t)
		session.enableExecutionFeedPersistence(context.Background(), environ, environ.Logger())
		environ.BindSync(syncConfig)

		// the feed is not bound to the stream here: only a stream writer
		// could write this trade
		session.UserDataStream.(*types.StandardStream).EmitTradeUpdate(persistTestTrade(1))
		require.NoError(t, session.CloseExecutionFeed(context.Background()))
		assert.Equal(t, 0, countTrades(t, environ))
	})

	t.Run("feed does not persist", func(t *testing.T) {
		environ, session := newPersistTestEnvironment(t)
		environ.BindSync(syncConfig)

		session.UserDataStream.(*types.StandardStream).EmitTradeUpdate(persistTestTrade(1))
		assert.Equal(t, 1, countTrades(t, environ))
	})
}
