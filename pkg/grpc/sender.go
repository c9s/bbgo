package grpc

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/c9s/bbgo/pkg/pb"
)

// marketDataBufferSize is the number of events a client may fall behind before
// it is disconnected.
const marketDataBufferSize = 4096

var errSlowClient = status.Error(codes.ResourceExhausted, "the client reads too slowly, market data buffer is full")

// marketDataSender queues the market data of one client, so that a single
// goroutine sends it. The exchange streams emit events from several goroutines,
// even within one session, while a grpc stream allows only one sender at a time.
type marketDataSender struct {
	// ctx is done when the subscription has to end, its cause is the reason.
	ctx  context.Context
	stop context.CancelCauseFunc

	events chan *pb.MarketData
}

func newMarketDataSender(ctx context.Context, size int) *marketDataSender {
	ctx, stop := context.WithCancelCause(ctx)
	return &marketDataSender{
		ctx:    ctx,
		stop:   stop,
		events: make(chan *pb.MarketData, size),
	}
}

// push queues an event without blocking the exchange stream. When the buffer is
// full it ends the subscription instead of dropping the event: a client can not
// detect a missing order book update.
func (s *marketDataSender) push(data *pb.MarketData) {
	if s.ctx.Err() != nil {
		return
	}

	select {
	case s.events <- data:
	default:
		s.stop(errSlowClient)
	}
}

// run sends the queued events until the subscription ends or send fails.
func (s *marketDataSender) run(send func(*pb.MarketData) error) {
	for {
		select {
		case <-s.ctx.Done():
			return
		case data := <-s.events:
			if err := send(data); err != nil {
				s.stop(err)
				return
			}
		}
	}
}
