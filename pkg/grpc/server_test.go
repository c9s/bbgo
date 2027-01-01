package grpc

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/pb"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

const (
	testSession = "test"
	testSymbol  = "BTCUSDT"
)

// dialServer serves the server with its real interceptor chain and returns a
// connection to it.
func dialServer(t *testing.T, s *Server) *grpc.ClientConn {
	t.Helper()

	lis := bufconn.Listen(1024 * 1024)
	grpcServer := s.newGRPCServer()
	go func() { _ = grpcServer.Serve(lis) }()
	t.Cleanup(grpcServer.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	return conn
}

// newTradingTest returns a client of a server whose testSession trades
// testSymbol on the returned mock exchange.
func newTradingTest(t *testing.T) (pb.TradingServiceClient, *mocks.MockExchange) {
	t.Helper()

	ex := mocks.NewMockExchange(gomock.NewController(t))
	ex.EXPECT().Name().Return(types.ExchangeBinance).AnyTimes()
	ex.EXPECT().NewStream().DoAndReturn(func() types.Stream {
		return &types.StandardStream{}
	}).AnyTimes()

	environ := bbgo.NewEnvironment()
	session := environ.AddExchange(testSession, ex)
	session.SetMarkets(types.MarketMap{testSymbol: Market(testSymbol)})

	return pb.NewTradingServiceClient(dialServer(t, &Server{Environ: environ})), ex
}

func TestTradingService_QueryIsUnimplemented(t *testing.T) {
	client, _ := newTradingTest(t)
	ctx := context.Background()

	_, err := client.QueryOrder(ctx, &pb.QueryOrderRequest{})
	assert.Equal(t, codes.Unimplemented, status.Code(err))

	_, err = client.QueryOrders(ctx, &pb.QueryOrdersRequest{})
	assert.Equal(t, codes.Unimplemented, status.Code(err))

	_, err = client.QueryTrades(ctx, &pb.QueryTradesRequest{})
	assert.Equal(t, codes.Unimplemented, status.Code(err))
}

func TestServer_RecoversPanic(t *testing.T) {
	t.Run("unary", func(t *testing.T) {
		client, ex := newTradingTest(t)
		ex.EXPECT().CancelOrders(gomock.Any(), gomock.Any()).
			DoAndReturn(func(context.Context, ...types.Order) error { panic("secret") }).Times(2)

		// the second call proves that the server is still serving
		for i := 0; i < 2; i++ {
			_, err := client.CancelOrder(context.Background(), &pb.CancelOrderRequest{Session: testSession, OrderId: "1"})
			assert.Equal(t, codes.Internal, status.Code(err))
			assert.NotContains(t, err.Error(), "secret")
		}
	})

	t.Run("stream", func(t *testing.T) {
		// without an environment the handler dereferences a nil pointer
		client := pb.NewUserDataServiceClient(dialServer(t, &Server{}))

		for i := 0; i < 2; i++ {
			stream, err := client.Subscribe(context.Background(), &pb.UserDataRequest{Session: testSession})
			require.NoError(t, err)
			_, err = stream.Recv()
			assert.Equal(t, codes.Internal, status.Code(err))
		}
	})
}

func TestTradingService_SubmitOrder(t *testing.T) {
	newOrder := func(mutate func(o *pb.SubmitOrder)) *pb.SubmitOrder {
		o := &pb.SubmitOrder{
			Symbol:    testSymbol,
			Side:      pb.Side_SELL,
			OrderType: pb.OrderType_LIMIT,
			Price:     "50000",
			Quantity:  "0.1",
		}
		if mutate != nil {
			mutate(o)
		}
		return o
	}

	t.Run("valid order", func(t *testing.T) {
		client, ex := newTradingTest(t)
		ex.EXPECT().SubmitOrder(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, o types.SubmitOrder) (*types.Order, error) {
				assert.Equal(t, types.OrderTypeLimit, o.Type)
				assert.Equal(t, types.SideTypeSell, o.Side)
				assert.Equal(t, testSymbol, o.Market.Symbol)
				return &types.Order{SubmitOrder: o, OrderID: 7}, nil
			})

		resp, err := client.SubmitOrder(context.Background(), &pb.SubmitOrderRequest{
			Session:      testSession,
			SubmitOrders: []*pb.SubmitOrder{newOrder(nil)},
		})
		require.NoError(t, err)
		require.Len(t, resp.Orders, 1)
		assert.Equal(t, "7", resp.Orders[0].Id)
	})

	// The mock has no SubmitOrder expectation, so the test also fails if the
	// valid order in front of the invalid one reaches the exchange.
	for name, mutate := range map[string]func(o *pb.SubmitOrder){
		"stop market":           func(o *pb.SubmitOrder) { o.OrderType = pb.OrderType_STOP_MARKET },
		"stop limit":            func(o *pb.SubmitOrder) { o.OrderType = pb.OrderType_STOP_LIMIT },
		"post only":             func(o *pb.SubmitOrder) { o.OrderType = pb.OrderType_POST_ONLY },
		"ioc limit":             func(o *pb.SubmitOrder) { o.OrderType = pb.OrderType_IOC_LIMIT },
		"unknown order type":    func(o *pb.SubmitOrder) { o.OrderType = 99 },
		"unknown side":          func(o *pb.SubmitOrder) { o.Side = 99 },
		"unknown time in force": func(o *pb.SubmitOrder) { o.TimeInForce = 99 },
		"unknown side effect":   func(o *pb.SubmitOrder) { o.SideEffect = 99 },
		"invalid price":         func(o *pb.SubmitOrder) { o.Price = "abc" },
		"invalid quantity":      func(o *pb.SubmitOrder) { o.Quantity = "1,000" },
		"invalid stop price":    func(o *pb.SubmitOrder) { o.StopPrice = "abc" },
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := newTradingTest(t)
			_, err := client.SubmitOrder(context.Background(), &pb.SubmitOrderRequest{
				Session:      testSession,
				SubmitOrders: []*pb.SubmitOrder{newOrder(nil), newOrder(mutate)},
			})
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			assert.ErrorContains(t, err, "submit_orders[1]")
		})
	}
}

func TestTradingService_CancelOrder(t *testing.T) {
	t.Run("passes the symbol and the market", func(t *testing.T) {
		client, ex := newTradingTest(t)
		ex.EXPECT().CancelOrders(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, orders ...types.Order) error {
				assert.Equal(t, uint64(123), orders[0].OrderID)
				assert.Equal(t, testSymbol, orders[0].Symbol)
				assert.Equal(t, testSymbol, orders[0].Market.Symbol)
				return nil
			})

		_, err := client.CancelOrder(context.Background(), &pb.CancelOrderRequest{
			Session: testSession, OrderId: "123", Symbol: testSymbol,
		})
		assert.NoError(t, err)
	})

	t.Run("symbol is optional and uuid is kept", func(t *testing.T) {
		client, ex := newTradingTest(t)
		ex.EXPECT().CancelOrders(gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ context.Context, orders ...types.Order) error {
				assert.Equal(t, uint64(0), orders[0].OrderID)
				assert.Equal(t, "5c35302086b8d500", orders[0].UUID)
				return nil
			})

		_, err := client.CancelOrder(context.Background(), &pb.CancelOrderRequest{
			Session: testSession, OrderId: "5c35302086b8d500",
		})
		assert.NoError(t, err)
	})

	t.Run("returns the exchange error", func(t *testing.T) {
		client, ex := newTradingTest(t)
		ex.EXPECT().CancelOrders(gomock.Any(), gomock.Any()).Return(errors.New("order not found"))

		_, err := client.CancelOrder(context.Background(), &pb.CancelOrderRequest{Session: testSession, OrderId: "123"})
		assert.ErrorContains(t, err, "order not found")
	})

	t.Run("requires an order id", func(t *testing.T) {
		client, _ := newTradingTest(t)
		_, err := client.CancelOrder(context.Background(), &pb.CancelOrderRequest{Session: testSession})
		assert.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}
