package grpc

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/pb"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

// fakeStream replaces the connection to the exchange with the connect function.
type fakeStream struct {
	types.StandardStream

	connect func(ctx context.Context, s *fakeStream) error
	closed  chan struct{}
}

func (s *fakeStream) Connect(ctx context.Context) error { return s.connect(ctx, s) }

func (s *fakeStream) Close() error {
	close(s.closed)
	return nil
}

var fakeRequest = &pb.SubscribeRequest{
	Subscriptions: []*pb.Subscription{
		{Exchange: testSession, Symbol: testSymbol, Channel: pb.Channel_BOOK, Depth: "full"},
		{Exchange: testSession, Symbol: testSymbol, Channel: pb.Channel_TRADE},
		{Exchange: testSession, Symbol: testSymbol, Channel: pb.Channel_KLINE, Interval: "1m"},
	},
}

// newFakeEnvironment returns an environment whose session uses the returned
// fakeStream for the next subscription.
func newFakeEnvironment(t *testing.T, connect func(ctx context.Context, s *fakeStream) error) (*bbgo.Environment, *fakeStream) {
	t.Helper()

	stream := &fakeStream{
		StandardStream: types.NewStandardStream(),
		connect:        connect,
		closed:         make(chan struct{}),
	}

	ex := mocks.NewMockExchange(gomock.NewController(t))
	ex.EXPECT().Name().Return(types.ExchangeBinance).AnyTimes()
	// the session itself creates two streams
	ex.EXPECT().NewStream().Return(&types.StandardStream{}).Times(2)
	environ := bbgo.NewEnvironment()
	environ.AddExchange(testSession, ex)
	ex.EXPECT().NewStream().Return(stream)
	return environ, stream
}

// subscribeFake subscribes to a server whose exchange stream is the returned fakeStream.
func subscribeFake(t *testing.T, connect func(ctx context.Context, s *fakeStream) error) (pb.MarketDataService_SubscribeClient, *fakeStream) {
	t.Helper()

	environ, stream := newFakeEnvironment(t, connect)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	client, err := pb.NewMarketDataServiceClient(dialServer(t, &Server{Environ: environ})).Subscribe(ctx, fakeRequest)
	require.NoError(t, err)
	return client, stream
}

func assertClosed(t *testing.T, stream *fakeStream) {
	t.Helper()
	select {
	case <-stream.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the exchange stream is not closed")
	}
}

// recordingServer is the server side of a subscription that records what is
// sent, and whether two goroutines were sending at the same time.
type recordingServer struct {
	pb.MarketDataService_SubscribeServer

	ctx        context.Context
	sending    atomic.Bool
	overlapped atomic.Bool
	sent       chan *pb.MarketData
}

func (s *recordingServer) Context() context.Context { return s.ctx }

func (s *recordingServer) Send(data *pb.MarketData) error {
	if !s.sending.CompareAndSwap(false, true) {
		s.overlapped.Store(true)
	}
	time.Sleep(10 * time.Microsecond)
	s.sending.Store(false)
	s.sent <- data
	return nil
}

// TestMarketDataService_ConcurrentEvents emits every channel from its own
// goroutine, like the exchange streams do. The client must get all the events,
// sent one at a time: grpc does not allow concurrent sends on a stream.
func TestMarketDataService_ConcurrentEvents(t *testing.T) {
	const n = 300

	environ, stream := newFakeEnvironment(t, func(_ context.Context, s *fakeStream) error {
		assert.Equal(t, types.DepthLevelFull, s.Subscriptions[0].Options.Depth)
		assert.True(t, s.GetPublicOnly())

		for _, emit := range []func(i uint64){
			func(i uint64) { s.EmitMarketTrade(types.Trade{ID: i, Symbol: testSymbol}) },
			func(uint64) { s.EmitKLineClosed(types.KLine{Symbol: testSymbol}) },
			func(uint64) { s.EmitBookUpdate(types.SliceOrderBook{Symbol: testSymbol}) },
		} {
			go func() {
				for i := uint64(0); i < n; i++ {
					emit(i)
				}
			}()
		}
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := &recordingServer{ctx: ctx, sent: make(chan *pb.MarketData, 3*n)}
	done := make(chan error, 1)
	go func() { done <- (&MarketDataService{Environ: environ}).Subscribe(fakeRequest, server) }()

	counts := map[pb.Channel]int{}
	for i := 0; i < 3*n; i++ {
		select {
		case data := <-server.sent:
			if data.Channel == pb.Channel_TRADE {
				assert.Equal(t, strconv.Itoa(counts[data.Channel]), data.Trades[0].Id, "trades are in order")
			}
			counts[data.Channel]++
		case <-time.After(10 * time.Second):
			t.Fatalf("only received %v", counts)
		}
	}
	assert.Equal(t, map[pb.Channel]int{pb.Channel_TRADE: n, pb.Channel_KLINE: n, pb.Channel_BOOK: n}, counts)
	assert.False(t, server.overlapped.Load(), "Send is called concurrently")

	// the subscription ends when the client leaves
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
	assertClosed(t, stream)
}

func TestMarketDataService_ConnectError(t *testing.T) {
	client, stream := subscribeFake(t, func(context.Context, *fakeStream) error {
		return errors.New("dial failed")
	})

	_, err := client.Recv()
	assert.Equal(t, codes.Unavailable, status.Code(err))
	assert.ErrorContains(t, err, "dial failed")
	assertClosed(t, stream)
}

func TestMarketDataService_SlowClient(t *testing.T) {
	client, stream := subscribeFake(t, func(ctx context.Context, s *fakeStream) error {
		for i := uint64(0); ctx.Err() == nil; i++ {
			s.EmitMarketTrade(types.Trade{ID: i, Symbol: testSymbol})
		}
		return nil
	})

	// the subscription ends although the client never read anything
	assertClosed(t, stream)

	// what the client still receives has no gap, then it learns the reason
	for i := 0; ; i++ {
		data, err := client.Recv()
		if err != nil {
			assert.Equal(t, codes.ResourceExhausted, status.Code(err))
			break
		}
		require.Equal(t, strconv.Itoa(i), data.Trades[0].Id)
	}
}
