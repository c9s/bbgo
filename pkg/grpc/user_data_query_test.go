package grpc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/pb"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

// queryExchange is an exchange that supports every query.
type queryExchange struct {
	*mocks.MockExchange
	orderQuery *mocks.MockExchangeOrderQueryService
	history    *mocks.MockExchangeTradeHistoryService
}

func (e *queryExchange) QueryOrder(ctx context.Context, q types.OrderQuery) (*types.Order, error) {
	return e.orderQuery.QueryOrder(ctx, q)
}

func (e *queryExchange) QueryOrderTrades(ctx context.Context, q types.OrderQuery) ([]types.Trade, error) {
	return e.orderQuery.QueryOrderTrades(ctx, q)
}

func (e *queryExchange) QueryTrades(ctx context.Context, symbol string, options *types.TradeQueryOptions) ([]types.Trade, error) {
	return e.history.QueryTrades(ctx, symbol, options)
}

func (e *queryExchange) QueryClosedOrders(
	ctx context.Context, symbol string, since, until time.Time, lastOrderID uint64,
) ([]types.Order, error) {
	return e.history.QueryClosedOrders(ctx, symbol, since, until, lastOrderID)
}

func newQueryClient(t *testing.T, base *mocks.MockExchange, ex types.Exchange) pb.UserDataServiceClient {
	t.Helper()

	base.EXPECT().Name().Return(types.ExchangeBinance).AnyTimes()
	base.EXPECT().NewStream().DoAndReturn(func() types.Stream {
		return &types.StandardStream{}
	}).AnyTimes()

	environ := bbgo.NewEnvironment()
	environ.AddExchange(testSession, ex)
	return pb.NewUserDataServiceClient(dialServer(t, &Server{Environ: environ}))
}

func newQueryTest(t *testing.T) (pb.UserDataServiceClient, *queryExchange) {
	t.Helper()

	ctrl := gomock.NewController(t)
	ex := &queryExchange{
		MockExchange: mocks.NewMockExchange(ctrl),
		orderQuery:   mocks.NewMockExchangeOrderQueryService(ctrl),
		history:      mocks.NewMockExchangeTradeHistoryService(ctrl),
	}
	return newQueryClient(t, ex.MockExchange, ex), ex
}

func testOrder(id uint64) types.Order {
	return types.Order{
		SubmitOrder: types.SubmitOrder{Symbol: testSymbol, Side: types.SideTypeSell, Type: types.OrderTypeLimit, Price: Number(50000)},
		Exchange:    types.ExchangeBinance,
		OrderID:     id,
	}
}

func TestUserDataService_QueryOrder(t *testing.T) {
	ctx := context.Background()
	orderUUID, clientOrderID := "OABC-12", "c-1"

	for name, c := range map[string]struct {
		request *pb.QueryOrderRequest
		query   types.OrderQuery
	}{
		"order id": {
			request: &pb.QueryOrderRequest{Id: "7", Symbol: testSymbol},
			query:   types.OrderQuery{OrderID: "7", Symbol: testSymbol},
		},
		"uuid": {
			request: &pb.QueryOrderRequest{Id: orderUUID},
			query:   types.OrderQuery{OrderID: orderUUID, OrderUUID: orderUUID},
		},
		"client order id": {
			request: &pb.QueryOrderRequest{ClientOrderId: clientOrderID, Symbol: testSymbol},
			query:   types.OrderQuery{ClientOrderID: clientOrderID, Symbol: testSymbol},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, ex := newQueryTest(t)
			order := testOrder(7)
			ex.orderQuery.EXPECT().QueryOrder(gomock.Any(), c.query).Return(&order, nil)

			c.request.Session = testSession
			resp, err := client.QueryOrder(ctx, c.request)
			require.NoError(t, err)
			assert.Equal(t, "7", resp.Order.Id)
			assert.Equal(t, pb.Side_SELL, resp.Order.Side)
		})
	}

	t.Run("no order", func(t *testing.T) {
		client, ex := newQueryTest(t)
		ex.orderQuery.EXPECT().QueryOrder(gomock.Any(), gomock.Any()).Return(nil, nil)

		_, err := client.QueryOrder(ctx, &pb.QueryOrderRequest{Session: testSession, Id: "7"})
		assert.Equal(t, codes.NotFound, status.Code(err))
	})
}

func TestUserDataService_QueryOpenOrders(t *testing.T) {
	client, ex := newQueryTest(t)
	ex.MockExchange.EXPECT().QueryOpenOrders(gomock.Any(), testSymbol).
		Return([]types.Order{testOrder(1), testOrder(2)}, nil)

	resp, err := client.QueryOpenOrders(context.Background(), &pb.QueryOpenOrdersRequest{Session: testSession, Symbol: testSymbol})
	require.NoError(t, err)
	require.Len(t, resp.Orders, 2)
	assert.Equal(t, "2", resp.Orders[1].Id)
}

func TestUserDataService_QueryClosedOrders(t *testing.T) {
	ctx := context.Background()
	since := time.UnixMilli(1_700_000_000_123)

	t.Run("range", func(t *testing.T) {
		client, ex := newQueryTest(t)
		until := since.Add(time.Hour)
		ex.history.EXPECT().QueryClosedOrders(gomock.Any(), testSymbol, since, until, uint64(5)).
			Return([]types.Order{testOrder(6)}, nil)

		resp, err := client.QueryClosedOrders(ctx, &pb.QueryClosedOrdersRequest{
			Session: testSession, Symbol: testSymbol,
			StartTime: since.UnixMilli(), EndTime: until.UnixMilli(), LastOrderId: 5,
		})
		require.NoError(t, err)
		require.Len(t, resp.Orders, 1)
		assert.Equal(t, "6", resp.Orders[0].Id)
	})

	t.Run("end time defaults to now", func(t *testing.T) {
		client, ex := newQueryTest(t)
		ex.history.EXPECT().QueryClosedOrders(gomock.Any(), testSymbol, since, gomock.Any(), uint64(0)).
			DoAndReturn(func(_ context.Context, _ string, _, until time.Time, _ uint64) ([]types.Order, error) {
				assert.WithinDuration(t, time.Now(), until, time.Minute)
				return nil, nil
			})

		_, err := client.QueryClosedOrders(ctx, &pb.QueryClosedOrdersRequest{
			Session: testSession, Symbol: testSymbol, StartTime: since.UnixMilli(),
		})
		assert.NoError(t, err)
	})
}

func TestUserDataService_QueryTrades(t *testing.T) {
	ctx := context.Background()
	since := time.UnixMilli(1_700_000_000_123)
	until := since.Add(time.Hour)

	for name, c := range map[string]struct {
		request *pb.QueryTradesRequest
		options *types.TradeQueryOptions
	}{
		"range": {
			request: &pb.QueryTradesRequest{StartTime: since.UnixMilli(), EndTime: until.UnixMilli(), Limit: 10},
			options: &types.TradeQueryOptions{StartTime: &since, EndTime: &until, Limit: 10},
		},
		"last trade id": {
			request: &pb.QueryTradesRequest{LastTradeId: 8},
			options: &types.TradeQueryOptions{LastTradeID: 8},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, ex := newQueryTest(t)
			ex.history.EXPECT().QueryTrades(gomock.Any(), testSymbol, c.options).
				Return([]types.Trade{{ID: 9, OrderID: 7, Symbol: testSymbol, Fee: Number(0.5)}}, nil)

			c.request.Session, c.request.Symbol = testSession, testSymbol
			resp, err := client.QueryTrades(ctx, c.request)
			require.NoError(t, err)
			require.Len(t, resp.Trades, 1)
			assert.Equal(t, testSession, resp.Trades[0].Session)
			assert.Equal(t, "9", resp.Trades[0].Id)
			assert.Equal(t, uint64(7), resp.Trades[0].OrderId)
			assert.Equal(t, "0.5", resp.Trades[0].Fee)
		})
	}
}

// callQueries sends one valid query to every query RPC.
func callQueries(client pb.UserDataServiceClient, session string) map[string]error {
	ctx := context.Background()
	errs := map[string]error{}
	_, errs["QueryOrder"] = client.QueryOrder(ctx, &pb.QueryOrderRequest{Session: session, Id: "1"})
	_, errs["QueryOpenOrders"] = client.QueryOpenOrders(ctx, &pb.QueryOpenOrdersRequest{Session: session, Symbol: testSymbol})
	_, errs["QueryClosedOrders"] = client.QueryClosedOrders(ctx, &pb.QueryClosedOrdersRequest{Session: session, Symbol: testSymbol, StartTime: 1})
	_, errs["QueryTrades"] = client.QueryTrades(ctx, &pb.QueryTradesRequest{Session: session, Symbol: testSymbol})
	return errs
}

func TestUserDataService_QueryErrors(t *testing.T) {
	t.Run("exchange error", func(t *testing.T) {
		client, ex := newQueryTest(t)
		exchangeErr := errors.New("invalid api key")
		ex.orderQuery.EXPECT().QueryOrder(gomock.Any(), gomock.Any()).Return(nil, exchangeErr)
		ex.MockExchange.EXPECT().QueryOpenOrders(gomock.Any(), gomock.Any()).Return(nil, exchangeErr)
		ex.history.EXPECT().QueryClosedOrders(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, exchangeErr)
		ex.history.EXPECT().QueryTrades(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil, exchangeErr)

		for name, err := range callQueries(client, testSession) {
			assert.ErrorContains(t, err, "invalid api key", name)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		client, _ := newQueryTest(t)
		for name, err := range callQueries(client, "unknown") {
			assert.Equal(t, codes.NotFound, status.Code(err), name)
		}
	})

	t.Run("empty session", func(t *testing.T) {
		client, _ := newQueryTest(t)
		for name, err := range callQueries(client, "") {
			assert.Equal(t, codes.InvalidArgument, status.Code(err), name)
		}
	})

	t.Run("unsupported by the exchange", func(t *testing.T) {
		ex := mocks.NewMockExchange(gomock.NewController(t))
		ex.EXPECT().QueryOpenOrders(gomock.Any(), testSymbol).Return(nil, nil)

		errs := callQueries(newQueryClient(t, ex, ex), testSession)
		assert.NoError(t, errs["QueryOpenOrders"], "every exchange supports it")
		delete(errs, "QueryOpenOrders")
		for name, err := range errs {
			assert.Equal(t, codes.Unimplemented, status.Code(err), name)
			assert.ErrorContains(t, err, "binance does not support "+name)
		}
	})
}

// The mocks have no expectation, so these also fail if the query reaches the
// exchange.
func TestUserDataService_QueryInvalidArgument(t *testing.T) {
	ctx := context.Background()
	client, _ := newQueryTest(t)

	for name, r := range map[string]*pb.QueryOrderRequest{
		"no id":    {},
		"both ids": {Id: "1", ClientOrderId: "c-1"},
	} {
		r.Session, r.Symbol = testSession, testSymbol
		_, err := client.QueryOrder(ctx, r)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "QueryOrder: %s", name)
	}

	_, err := client.QueryOpenOrders(ctx, &pb.QueryOpenOrdersRequest{Session: testSession})
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "QueryOpenOrders: no symbol")

	for name, r := range map[string]*pb.QueryClosedOrdersRequest{
		"no symbol":            {StartTime: 1},
		"no start time":        {Symbol: testSymbol, LastOrderId: 1},
		"negative start time":  {Symbol: testSymbol, StartTime: -1},
		"end before the start": {Symbol: testSymbol, StartTime: 2, EndTime: 1},
	} {
		r.Session = testSession
		_, err := client.QueryClosedOrders(ctx, r)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "QueryClosedOrders: %s", name)
	}

	for name, r := range map[string]*pb.QueryTradesRequest{
		"no symbol":             {},
		"end without the start": {Symbol: testSymbol, EndTime: 1},
		"negative limit":        {Symbol: testSymbol, Limit: -1},
	} {
		r.Session = testSession
		_, err := client.QueryTrades(ctx, r)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "QueryTrades: %s", name)
	}
}
