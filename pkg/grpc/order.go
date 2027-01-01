package grpc

import (
	"context"
	"errors"
	"fmt"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/types"
)

const (
	// submitOrderTimeout limits a SubmitOrder call, retries included.
	submitOrderTimeout = time.Minute

	submitOrderRetryDelay    = 200 * time.Millisecond
	submitOrderMaxRetryDelay = 5 * time.Second
)

// placeOrders submits the orders and retries the failed ones until all of them
// are created or submitOrderTimeout is over. Both results are indexed like
// submitOrders: an order is either created or has an error.
//
// bbgo.BatchRetryPlaceOrder is not used because it replaces the error of the
// exchange with the one of the context when the time is over, and retries one
// order until then before it gets to the next one.
func placeOrders(ctx context.Context, ex types.Exchange, submitOrders []types.SubmitOrder) ([]*types.Order, []error) {
	ctx, cancel := context.WithTimeout(ctx, submitOrderTimeout)
	defer cancel()

	created := make([]*types.Order, len(submitOrders))
	errs := make([]error, len(submitOrders))

	for delay := submitOrderRetryDelay; ; delay = min(2*delay, submitOrderMaxRetryDelay) {
		retry := false
		for i, submitOrder := range submitOrders {
			if created[i] != nil {
				continue
			}

			// not submitted at all, a retry keeps the error it already has
			if ctx.Err() != nil {
				if errs[i] == nil {
					errs[i] = fmt.Errorf("not submitted: %w", ctx.Err())
				}
				continue
			}

			order, err := ex.SubmitOrder(ctx, submitOrder)
			if err == nil && order == nil {
				err = errors.New("the exchange returned no order")
			}

			if err != nil {
				log.WithError(err).Warnf("grpc: submit order error: %s", submitOrder.String())
				// the time was over during this attempt, the error before it tells more
				if ctx.Err() != nil && errs[i] != nil {
					err = fmt.Errorf("%w, previous error: %w", err, errs[i])
				}
				errs[i] = err
				retry = true
				continue
			}

			created[i], errs[i] = order, nil
		}

		if !retry {
			return created, errs
		}

		select {
		case <-ctx.Done():
			return created, errs
		case <-time.After(delay):
		}
	}
}
