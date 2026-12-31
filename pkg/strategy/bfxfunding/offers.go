package bfxfunding

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
)

const (
	responseStatusSuccess = "SUCCESS"

	// Bitfinex accepts up to 8 decimals for the funding rate and amount
	offerPrecision = 8

	// offerRequestTimeout bounds the requests that change the offers, they are not aborted by a shutdown
	offerRequestTimeout = 10 * time.Second

	minCancelRetryDelay = time.Second
	maxCancelRetryDelay = time.Minute
)

// trackedOffer is the strategy side state of an active funding offer
type trackedOffer struct {
	Tier Tier

	// Floor is the high rate zone floor when a high rate offer was placed
	Floor float64
}

// offerTracker maps the active funding offers to the tiers they were placed for
type offerTracker struct {
	mu     sync.Mutex
	offers map[int64]trackedOffer
}

func newOfferTracker() *offerTracker {
	return &offerTracker{offers: make(map[int64]trackedOffer)}
}

func (t *offerTracker) Add(id int64, o trackedOffer) {
	t.mu.Lock()
	t.offers[id] = o
	t.mu.Unlock()
}

func (t *offerTracker) Get(id int64) (trackedOffer, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o, ok := t.offers[id]
	return o, ok
}

func (t *offerTracker) Remove(id int64) {
	t.mu.Lock()
	delete(t.offers, id)
	t.mu.Unlock()
}

// Retain drops the offers that are not active anymore
func (t *offerTracker) Retain(active map[int64]struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.offers {
		if _, ok := active[id]; !ok {
			delete(t.offers, id)
		}
	}
}

// walletCurrency converts the funding symbol to the wallet currency, e.g. fUST -> UST
func walletCurrency(symbol string) string {
	return strings.TrimPrefix(symbol, "f")
}

func (s *Strategy) queryFundingWallet(ctx context.Context) (*bfxapi.Wallet, error) {
	wallets, err := s.client.NewGetWalletsRequest().Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("unable to query wallets: %w", err)
	}

	currency := walletCurrency(s.Currency)
	for _, w := range wallets {
		if w.Type == bfxapi.WalletTypeFunding && w.Currency == currency {
			return &w, nil
		}
	}

	return nil, fmt.Errorf("funding wallet of %s not found", currency)
}

func (s *Strategy) queryActiveOffers(ctx context.Context) ([]bfxapi.FundingOffer, error) {
	offers, err := s.client.Funding().NewGetActiveFundingOffersRequest().Symbol(s.Currency).Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("unable to query active funding offers: %w", err)
	}

	return offers, nil
}

// queryLentHigh returns the lent amount that belongs to the high rate tier.
// The exchange doesn't tell which offer a loan came from, so the loans are classified by the current zone.
func (s *Strategy) queryLentHigh(ctx context.Context, zone HighRateZone) (float64, error) {
	// a loan becomes a credit when the borrower uses it in a position. Querying the loans first could count
	// the one that moves in between twice, but never misses it.
	loans, err := s.client.Funding().NewGetFundingLoansRequest().Symbol(s.Currency).Do(ctx)
	if err != nil {
		return 0, fmt.Errorf("unable to query funding loans: %w", err)
	}

	credits, err := s.client.Funding().NewGetFundingCreditsRequest().Symbol(s.Currency).Do(ctx)
	if err != nil {
		return 0, fmt.Errorf("unable to query funding credits: %w", err)
	}

	var lent float64
	for _, l := range append(loans, credits...) {
		if l.Side != bfxapi.FundingSideBorrower && zone.contains(l.Rate.Float64()) {
			lent += l.Amount.Abs().Float64()
		}
	}

	return lent, nil
}

func (s *Strategy) submitOffer(ctx context.Context, spec OfferSpec, floor float64) (*bfxapi.FundingOffer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// an aborted request could still place the offer, so let it finish once it's sent
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), offerRequestTimeout)
	defer cancel()

	amount := fixedpoint.NewFromFloat(spec.Amount).Round(offerPrecision, fixedpoint.Down)
	rate := fixedpoint.NewFromFloat(spec.Rate).Round(offerPrecision, fixedpoint.HalfUp)

	resp, err := s.client.Funding().NewSubmitFundingOfferRequest().
		Symbol(s.Currency).
		Amount(amount.String()).
		Rate(rate.String()).
		Period(spec.Period).
		OfferType(bfxapi.FundingOfferTypeLimit).
		Notify(false).
		Hidden(false).
		AutoRenew(false).
		Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("unable to submit %s: %w", spec, err)
	}

	if resp.Status != responseStatusSuccess {
		return nil, fmt.Errorf("unable to submit %s: %s %s", spec, resp.Status, resp.Text)
	}

	offer := resp.FundingOffer
	s.tracker.Add(offer.ID, trackedOffer{Tier: spec.Tier, Floor: floor})
	return &offer, nil
}

func (s *Strategy) cancelOffer(ctx context.Context, id int64) error {
	ctx, cancel := context.WithTimeout(ctx, offerRequestTimeout)
	defer cancel()

	resp, err := s.client.Funding().NewCancelFundingOfferRequest().Id(id).Do(ctx)
	if err != nil {
		return fmt.Errorf("unable to cancel funding offer %d: %w", id, err)
	}

	if resp.Status != responseStatusSuccess {
		text := ""
		if resp.Text != nil {
			text = *resp.Text
		}

		return fmt.Errorf("unable to cancel funding offer %d: %s %s", id, resp.Status, text)
	}

	s.tracker.Remove(id)
	return nil
}

// cancelAllOffers cancels the active offers and retries until the exchange reports none, or ctx is done.
func (s *Strategy) cancelAllOffers(ctx context.Context) error {
	for delay := minCancelRetryDelay; ; delay = min(delay*2, maxCancelRetryDelay) {
		remaining, err := s.cancelActiveOffers(ctx)
		if err == nil && remaining == 0 {
			return nil
		}

		if err != nil {
			s.logger.WithError(err).Errorf("unable to cancel all the funding offers, retrying in %s", delay)
		}

		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(delay):
		}
	}
}

// cancelActiveOffers cancels the active offers once and returns the number of the offers still active after that.
func (s *Strategy) cancelActiveOffers(ctx context.Context) (remaining int, err error) {
	offers, err := s.queryActiveOffers(ctx)
	if err != nil || len(offers) == 0 {
		return 0, err
	}

	var errs []error
	for _, o := range offers {
		if err := s.cancelOffer(ctx, o.ID); err != nil {
			// it fails as well when the offer was just filled, the query below tells
			errs = append(errs, err)
			continue
		}

		s.logger.Infof("canceled funding offer %d: %s @ %s for %sd", o.ID, o.Amount, o.Rate, o.Period)
	}

	offers, err = s.queryActiveOffers(ctx)
	if err != nil {
		return 0, errors.Join(append(errs, err)...)
	}

	if len(offers) == 0 {
		return 0, nil
	}

	return len(offers), errors.Join(errs...)
}
