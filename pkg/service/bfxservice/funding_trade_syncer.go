package bfxservice

import (
	"context"
	"fmt"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/types"
)

// maxTradePageLimit is the max number of trades returned by the public trades endpoint per request
const maxTradePageLimit = 10000

const (
	sortAscending  = 1
	sortDescending = -1
)

// the public trades endpoint allows about 15 requests per minute per IP,
// so the limiter is shared by all the syncers in the process.
var defaultTradeSyncLimiter = rate.NewLimiter(rate.Every(4*time.Second), 1)

// FundingTradeSyncer pages through the public funding trades of a funding symbol, e.g. fUST.
// The endpoint is public, so the client needs no credentials.
type FundingTradeSyncer struct {
	client  *bfxapi.Client
	symbol  string
	limiter *rate.Limiter
	logger  logrus.FieldLogger

	pageLimit int
}

func NewFundingTradeSyncer(client *bfxapi.Client, symbol string, logger logrus.FieldLogger) *FundingTradeSyncer {
	return &FundingTradeSyncer{
		client:    client,
		symbol:    symbol,
		limiter:   defaultTradeSyncLimiter,
		logger:    logger,
		pageLimit: maxTradePageLimit,
	}
}

// Forward fetches the trades from since (inclusive) until now, the oldest first.
func (s *FundingTradeSyncer) Forward(ctx context.Context, since time.Time, onPage func(trades []FundingTrade) error) error {
	return s.walk(ctx, sortAscending, since, time.Time{}, onPage)
}

// Backward fetches the trades from until back to since (both inclusive), the newest first.
func (s *FundingTradeSyncer) Backward(
	ctx context.Context, since, until time.Time, onPage func(trades []FundingTrade) error,
) error {
	return s.walk(ctx, sortDescending, since, until, onPage)
}

// walk moves the cursor from one end of [since, until] to the other. Both bounds of the
// endpoint are inclusive, so a page starts with the trades at the time the previous page
// ended with, and their IDs are kept to filter out the duplicates.
func (s *FundingTradeSyncer) walk(
	ctx context.Context, sort int, since, until time.Time, onPage func(trades []FundingTrade) error,
) error {
	seen := make(map[int64]struct{})
	for pages := 1; ; pages++ {
		if err := s.limiter.Wait(ctx); err != nil {
			return err
		}

		req := s.client.NewGetPublicTradeHistoryBySymbolRequest().
			Symbol(s.symbol).
			Start(since).
			Limit(s.pageLimit).
			Sort(sort)
		if !until.IsZero() {
			req.End(until)
		}

		resp, err := req.Do(ctx)
		if err != nil {
			return fmt.Errorf("unable to query public funding trades of %s: %w", s.symbol, err)
		}

		page := make([]FundingTrade, 0, len(resp.FundingTrades))
		for _, pt := range resp.FundingTrades {
			if _, ok := seen[pt.ID]; !ok {
				page = append(page, toFundingTrade(pt))
			}
		}

		if len(page) > 0 {
			if err := onPage(page); err != nil {
				return err
			}
		}

		if len(resp.FundingTrades) < s.pageLimit {
			return nil
		}

		cursor := &since
		if sort == sortDescending {
			cursor = &until
		}

		last := resp.FundingTrades[len(resp.FundingTrades)-1].CreatedAt.Time()
		clear(seen)
		if last.Equal(*cursor) {
			// a full page of trades at the same millisecond would never move the cursor
			last = last.Add(time.Duration(sort) * time.Millisecond)
		} else {
			for _, pt := range resp.FundingTrades {
				if pt.CreatedAt.Time().Equal(last) {
					seen[pt.ID] = struct{}{}
				}
			}
		}

		*cursor = last
		if pages%10 == 0 {
			s.logger.Infof("syncing %s funding trades, %d pages fetched, cursor: %s", s.symbol, pages, last)
		}
	}
}

func toFundingTrade(pt bfxapi.PublicFundingTrade) FundingTrade {
	return FundingTrade{
		ID:     pt.ID,
		Time:   types.Time(pt.CreatedAt),
		Amount: pt.Amount,
		Rate:   pt.Rate,
		Period: pt.Period,
	}
}
