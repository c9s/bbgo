package grpc

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/pb"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

// submitTwoOrders submits the orders "a" and "b" to an exchange that answers
// with submit. It runs with a fake clock and returns the time that passed.
func submitTwoOrders(
	t *testing.T, submit func(ctx context.Context, clientOrderID string) error,
) (resp *pb.SubmitOrderResponse, elapsed time.Duration, err error) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) {
		ex := mocks.NewMockExchange(gomock.NewController(t))
		ex.EXPECT().SubmitOrder(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, o types.SubmitOrder) (*types.Order, error) {
				if err := submit(ctx, o.ClientOrderID); err != nil {
					return nil, err
				}
				return &types.Order{SubmitOrder: o, OrderID: 1}, nil
			}).AnyTimes()

		environ := bbgo.NewEnvironment()
		environ.AddExchangeSession(testSession, &bbgo.ExchangeSession{Exchange: ex})

		newOrder := func(id string) *pb.SubmitOrder {
			return &pb.SubmitOrder{ClientOrderId: id, Symbol: testSymbol, OrderType: pb.OrderType_LIMIT, Price: "1", Quantity: "1"}
		}

		start := time.Now()
		resp, err = (&TradingService{Environ: environ}).SubmitOrder(t.Context(), &pb.SubmitOrderRequest{
			Session:      testSession,
			SubmitOrders: []*pb.SubmitOrder{newOrder("a"), newOrder("b")},
		})
		elapsed = time.Since(start)
	})
	return resp, elapsed, err
}

func clientOrderIDs(resp *pb.SubmitOrderResponse) (ids []string) {
	for _, o := range resp.Orders {
		ids = append(ids, o.ClientOrderId)
	}
	return ids
}

func TestSubmitOrder_PartialFailure(t *testing.T) {
	calls := map[string]int{}
	// the failing order comes first and must not hold up the other one
	resp, elapsed, err := submitTwoOrders(t, func(_ context.Context, id string) error {
		calls[id]++
		if id == "a" {
			return errors.New("insufficient balance")
		}
		return nil
	})

	require.NoError(t, err, "an error would make grpc drop the created order")
	assert.Equal(t, []string{"b"}, clientOrderIDs(resp))
	assert.Equal(t, "submit_orders[0]: insufficient balance", resp.Error.GetErrorMessage())
	assert.Equal(t, time.Minute, elapsed)
	assert.Equal(t, 1, calls["b"], "a created order is never submitted again")
	assert.Greater(t, calls["a"], 5)
	assert.Less(t, calls["a"], 30)
}

func TestSubmitOrder_RetrySucceeds(t *testing.T) {
	calls := map[string]int{}
	resp, elapsed, err := submitTwoOrders(t, func(_ context.Context, id string) error {
		calls[id]++
		if id == "a" && calls[id] < 3 {
			return errors.New("temporary error")
		}
		return nil
	})

	require.NoError(t, err)
	assert.Nil(t, resp.Error)
	assert.Equal(t, []string{"a", "b"}, clientOrderIDs(resp), "in the order of the request")
	assert.Equal(t, map[string]int{"a": 3, "b": 1}, calls)
	assert.Equal(t, 600*time.Millisecond, elapsed)
}

func TestSubmitOrder_AllFailed(t *testing.T) {
	_, elapsed, err := submitTwoOrders(t, func(_ context.Context, id string) error {
		return errors.New("rejected " + id)
	})

	assert.ErrorContains(t, err, "submit_orders[0]: rejected a")
	assert.ErrorContains(t, err, "submit_orders[1]: rejected b")
	assert.Equal(t, time.Minute, elapsed)
}

// TestSubmitOrder_ExchangeHangs checks that the limit also ends an attempt that
// does not return.
func TestSubmitOrder_ExchangeHangs(t *testing.T) {
	t.Run("first attempt", func(t *testing.T) {
		_, elapsed, err := submitTwoOrders(t, func(ctx context.Context, id string) error {
			assert.Equal(t, "a", id, "b is not submitted after the time is over")
			<-ctx.Done()
			return ctx.Err()
		})

		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorContains(t, err, "submit_orders[1]: not submitted")
		assert.Equal(t, time.Minute, elapsed)
	})

	t.Run("retry", func(t *testing.T) {
		calls := 0
		_, elapsed, err := submitTwoOrders(t, func(ctx context.Context, id string) error {
			if calls++; calls <= 2 {
				return errors.New("rejected " + id)
			}
			<-ctx.Done()
			return ctx.Err()
		})

		// the reason of the earlier failure is not lost
		assert.ErrorContains(t, err, "submit_orders[0]: context deadline exceeded, previous error: rejected a")
		assert.ErrorContains(t, err, "submit_orders[1]: rejected b")
		assert.Equal(t, time.Minute, elapsed)
	})
}
