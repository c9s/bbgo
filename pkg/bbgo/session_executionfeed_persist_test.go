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
	// every connection to :memory: opens a database of its own: keep one,
	// for the writers that run on their own goroutines
	db.DB.SetMaxOpenConns(1)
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
		environ.BindSync(context.Background(), syncConfig)

		// the feed is not bound to the stream here: only a stream writer
		// could write this trade
		session.UserDataStream.(*types.StandardStream).EmitTradeUpdate(persistTestTrade(1))
		require.NoError(t, session.CloseExecutionFeed(context.Background()))
		assert.Equal(t, 0, countTrades(t, environ))
	})

	t.Run("feed does not persist", func(t *testing.T) {
		environ, session := newPersistTestEnvironment(t)
		environ.BindSync(context.Background(), syncConfig)

		session.UserDataStream.(*types.StandardStream).EmitTradeUpdate(persistTestTrade(1))
		assert.Equal(t, 1, countTrades(t, environ))
	})
}

// futuresTestExchange is a mock exchange with the futures position risk
// service.
type futuresTestExchange struct {
	*mocks.MockExchange
	*fakePositionRiskQuerier
}

func (e *futuresTestExchange) SetLeverage(ctx context.Context, symbol string, leverage int) error {
	return nil
}

func (e *futuresTestExchange) QueryFundingFeeHistory(
	ctx context.Context, symbol string, startTime, endTime *time.Time,
) ([]types.FundingFee, error) {
	return nil, nil
}

func TestBindSync_FuturesPositionWriter(t *testing.T) {
	syncConfig := &SyncConfig{}
	require.NoError(t, yaml.Unmarshal([]byte(`userDataStream: {futuresPosition: true, futuresPositionQuietPeriod: 20ms}`), syncConfig))

	setup := func(t *testing.T, futures bool) (*Environment, *ExchangeSession, *fakePositionRiskQuerier) {
		environ, session := newPersistTestEnvironment(t)
		querier := newFakePositionRiskQuerier()
		session.Exchange = &futuresTestExchange{MockExchange: session.Exchange.(*mocks.MockExchange), fakePositionRiskQuerier: querier}
		session.Futures = futures
		environ.SyncService = &service.SyncService{FuturesService: service.NewFuturesService(environ.DatabaseService.DB)}

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		environ.BindSync(ctx, syncConfig)
		return environ, session, querier
	}

	countRisks := func(t *testing.T, environ *Environment) int {
		var n int
		require.NoError(t, environ.DatabaseService.DB.Get(&n, "SELECT COUNT(*) FROM futures_position_risks"))
		return n
	}

	t.Run("futures session", func(t *testing.T) {
		environ, session, querier := setup(t, true)
		stream := session.UserDataStream.(*types.StandardStream)
		for i := uint64(1); i <= 10; i++ {
			stream.EmitTradeUpdate(persistTestTrade(i))
		}

		assert.Equal(t, []string{"BTCUSDT"}, waitForQuery(t, querier, time.Second))
		assert.Eventually(t, func() bool { return countRisks(t, environ) == 1 }, time.Second, 5*time.Millisecond)
		assert.Len(t, querier.Calls(), 1, "ten trades, one query")
	})

	t.Run("spot session", func(t *testing.T) {
		environ, session, querier := setup(t, false)
		session.UserDataStream.(*types.StandardStream).EmitTradeUpdate(persistTestTrade(1))

		time.Sleep(100 * time.Millisecond)
		assert.Empty(t, querier.Calls())
		assert.Equal(t, 0, countRisks(t, environ))
	})
}
