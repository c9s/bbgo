// Package pancakelp provides liquidity to one PancakeSwap v3 pool and reports
// the trades its own position makes.
//
// It opens one position when there is none, keeps it when the program stops and
// picks it up again on the next start. It does not rebalance.
package pancakelp

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/chain/evm"
	"github.com/c9s/bbgo/pkg/chain/evm/stream"
	"github.com/c9s/bbgo/pkg/chain/evm/token"
	v3 "github.com/c9s/bbgo/pkg/defi/uniswap/v3"
	"github.com/c9s/bbgo/pkg/fixedpoint"
)

const ID = "pancakelp"

const deploymentName = "pancakeswap"

const (
	defaultSlippageBps       = 100
	defaultConfirmations     = 3
	defaultMaxBackfillBlocks = 5000

	restartDelay = 10 * time.Second
	syncInterval = time.Minute
)

var log = logrus.WithField("strategy", ID)

func init() {
	bbgo.RegisterStrategy(ID, &Strategy{})
}

type Strategy struct {
	Environment *bbgo.Environment `json:"-" yaml:"-"`

	// ChainSession is the name of the chain session to use.
	ChainSession string `json:"chainSession"`

	// Base and Quote are token symbols or addresses, and Fee selects the pool:
	// 500 is 0.05%.
	Base  string `json:"base"`
	Quote string `json:"quote"`
	Fee   uint32 `json:"fee"`

	// BaseAmount and QuoteAmount are the most to deposit. The pool takes the two
	// in the ratio its price dictates, so one of them is usually not used up.
	BaseAmount  fixedpoint.Value `json:"baseAmount"`
	QuoteAmount fixedpoint.Value `json:"quoteAmount"`

	// RangePercent is the half width of the price range around the price at the
	// time of the mint: 10 is ±10%. LowerPrice and UpperPrice, in quote per
	// base, set the range explicitly instead.
	RangePercent float64 `json:"rangePercent"`
	LowerPrice   float64 `json:"lowerPrice"`
	UpperPrice   float64 `json:"upperPrice"`

	// SlippageBps is how far the price may move before the mint is mined.
	SlippageBps int `json:"slippageBps"`

	// TokenID takes over a given position instead of looking for one.
	TokenID uint64 `json:"tokenId"`

	// Confirmations is how many blocks to stay behind the head.
	Confirmations int `json:"confirmations"`

	// MaxBackfillBlocks is the longest gap to read again after a restart. The
	// fills of a longer one are not counted.
	MaxBackfillBlocks uint64 `json:"maxBackfillBlocks"`

	// DryRun prints the mint instead of sending it.
	DryRun bool `json:"dryRun"`

	State *State `json:"-" persistence:"state"`

	session *bbgo.ChainSession
	client  liquidityClient
	reader  blockReader
	tracker *tracker

	fillCallbacks []func(f *Fill)
}

// liquidityClient is the part of the v3 client the strategy uses.
type liquidityClient interface {
	PoolOf(ctx context.Context, tokenA, tokenB common.Address, fee uint32) (*v3.Pool, error)
	Position(ctx context.Context, tokenID, blockNumber *big.Int) (*v3.Position, error)
	PositionOwner(ctx context.Context, tokenID *big.Int) (common.Address, error)
	PositionsOf(ctx context.Context, owner common.Address) ([]*v3.Position, error)
	SqrtPriceAt(ctx context.Context, pool common.Address, blockNumber *big.Int) (*big.Int, error)
	PlanMint(ctx context.Context, req v3.MintRequest) (*v3.MintPlan, error)
	Mint(ctx context.Context, req v3.MintRequest) (*v3.MintResult, error)
	PositionManagerAddress() common.Address
}

type blockReader interface {
	BlockNumber(ctx context.Context) (uint64, error)
	BlockByNumber(ctx context.Context, number *big.Int, fullTx bool) (*evm.Block, error)
}

func (s *Strategy) ID() string {
	return ID
}

func (s *Strategy) InstanceID() string {
	return fmt.Sprintf("%s:%s:%s-%s:%d", ID, s.ChainSession, s.Base, s.Quote, s.Fee)
}

func (s *Strategy) Defaults() error {
	if s.SlippageBps == 0 {
		s.SlippageBps = defaultSlippageBps
	}

	if s.Confirmations == 0 {
		s.Confirmations = defaultConfirmations
	}

	if s.MaxBackfillBlocks == 0 {
		s.MaxBackfillBlocks = defaultMaxBackfillBlocks
	}

	return nil
}

func (s *Strategy) Validate() error {
	if s.ChainSession == "" {
		return errors.New("chainSession is required")
	}

	if s.Base == "" || s.Quote == "" || s.Fee == 0 {
		return errors.New("base, quote and fee are required")
	}

	if s.BaseAmount.Sign() < 0 || s.QuoteAmount.Sign() < 0 {
		return errors.New("baseAmount and quoteAmount must not be negative")
	}

	if s.Confirmations < 0 {
		return errors.New("confirmations must not be negative")
	}

	explicit := s.LowerPrice != 0 || s.UpperPrice != 0

	switch {
	case explicit && s.RangePercent != 0:
		return errors.New("set either rangePercent or lowerPrice and upperPrice")
	case explicit && !(s.LowerPrice > 0 && s.UpperPrice > s.LowerPrice):
		return errors.New("lowerPrice must be positive and below upperPrice")
	case !explicit && s.TokenID == 0 && !(s.RangePercent > 0 && s.RangePercent < 100):
		return errors.New("rangePercent must be between 0 and 100, or set lowerPrice and upperPrice")
	}

	return nil
}

// notifyf sends a formatted message, which also logs it. The formatting happens
// here because bbgo.Notify only formats plain values, not a Stringer.
func notifyf(format string, args ...any) {
	bbgo.Notify("%s", fmt.Sprintf(format, args...))
}

func (s *Strategy) CrossSubscribe(sessions map[string]*bbgo.ExchangeSession) {}

// OnFill registers a callback for every trade of the position. It is called on
// the block stream's goroutine, in chain order.
func (s *Strategy) OnFill(cb func(f *Fill)) {
	s.fillCallbacks = append(s.fillCallbacks, cb)
}

func (s *Strategy) CrossRun(
	ctx context.Context, _ bbgo.OrderExecutionRouter, _ map[string]*bbgo.ExchangeSession,
) error {
	session, ok := s.Environment.ChainSession(s.ChainSession)
	if !ok {
		return fmt.Errorf("chain session %s is not defined in chainSessions", s.ChainSession)
	}

	s.session = session

	options := v3.Options{
		Deployment: deploymentName,
		Tokens:     session.TokenRegistry(),
		Allowance:  session.AllowanceConfig(),
	}

	if sender := session.Sender(); sender != nil {
		options.Sender = sender
	}

	client, err := v3.NewClient(ctx, session.EVMChain(), session.Client(), options)
	if err != nil {
		return err
	}

	s.client = client
	s.reader = session.Client()

	market, pool, err := s.resolvePool(ctx)
	if err != nil {
		return err
	}

	position, mintedAt, err := s.findOrMint(ctx, market, pool)
	if err != nil {
		return err
	}

	if position == nil {
		log.Infof("%s: dry run, there is no position to follow", market)
		return nil
	}

	if err := s.setupTracker(market, pool, position); err != nil {
		return err
	}

	if mintedAt > 0 {
		err = s.startBeforeMint(ctx, position.TokenID, mintedAt)
	} else {
		err = s.resume(ctx, position.TokenID)
	}

	if err != nil {
		return err
	}

	bbgo.Sync(ctx, s)
	notifyf("%s: following position #%s in [%.8f, %.8f], price %.8f", market, position.TokenID,
		s.lowerPrice(), s.upperPrice(), market.price(s.tracker.state.SqrtPriceX96))

	streamCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		s.follow(streamCtx)
	}()

	bbgo.OnShutdown(ctx, func(shutdownCtx context.Context, wg *sync.WaitGroup) {
		defer wg.Done()

		// the state belongs to the stream goroutine until it has returned
		cancel()
		<-done

		bbgo.Sync(shutdownCtx, s)

		status := "stays open"
		if s.State.Liquidity.Sign() == 0 {
			status = "has no liquidity left"
		}

		log.Infof("%s: position #%s %s, %s",
			market, s.State.TokenID, status, s.State.Totals.describe(market))
	})

	return nil
}

func (s *Strategy) resolvePool(ctx context.Context) (Market, *v3.Pool, error) {
	var market Market
	var err error

	registry := s.session.TokenRegistry()

	if market.Base, err = registry.Resolve(ctx, s.Base); err != nil {
		return market, nil, err
	}

	if market.Quote, err = registry.Resolve(ctx, s.Quote); err != nil {
		return market, nil, err
	}

	pool, err := s.client.PoolOf(ctx, market.Base.Address, market.Quote.Address, s.Fee)
	if err != nil {
		return market, nil, err
	}

	market.BaseIsToken0 = pool.Token0 == market.Base.Address

	return market, pool, nil
}

// findOrMint returns the position to follow, minting one when the account has
// none in this pool. The chain decides, not the persisted state, so losing the
// state cannot lead to a second position.
//
// mintedAt is the block of a new position. The position is nil in a dry run
// that would have minted one.
func (s *Strategy) findOrMint(
	ctx context.Context, market Market, pool *v3.Pool,
) (position *v3.Position, mintedAt uint64, err error) {
	if s.TokenID != 0 {
		position, err := s.configuredPosition(ctx, pool)
		return position, 0, err
	}

	if !s.session.HasAddress() {
		return nil, 0, fmt.Errorf("chain session %s has neither a private key nor an address", s.session.Name)
	}

	positions, err := s.client.PositionsOf(ctx, s.session.EVMAddress())
	if err != nil {
		return nil, 0, err
	}

	var candidates []*v3.Position

	for _, p := range positions {
		if p.Token0 != pool.Token0 || p.Token1 != pool.Token1 || p.Fee != pool.Fee || p.Liquidity.Sign() == 0 {
			continue
		}

		if s.State != nil && s.State.TokenID != nil && s.State.TokenID.Cmp(p.TokenID) == 0 {
			log.Infof("%s: resuming %s", market, p)
			return p, 0, nil
		}

		candidates = append(candidates, p)
	}

	switch len(candidates) {
	case 0:
		return s.mint(ctx, market, pool)
	case 1:
		log.Infof("%s: taking over %s", market, candidates[0])
		return candidates[0], 0, nil
	}

	return nil, 0, fmt.Errorf("the account has %d positions in the pool %s, set tokenId to choose one: %v",
		len(candidates), pool.Address.Hex(), candidates)
}

func (s *Strategy) configuredPosition(ctx context.Context, pool *v3.Pool) (*v3.Position, error) {
	tokenID := new(big.Int).SetUint64(s.TokenID)

	position, err := s.client.Position(ctx, tokenID, nil)
	if err != nil {
		return nil, err
	}

	if position.Token0 != pool.Token0 || position.Token1 != pool.Token1 || position.Fee != pool.Fee {
		return nil, fmt.Errorf("position #%s belongs to another pool than %s", tokenID, pool.Address.Hex())
	}

	if position.Liquidity.Sign() == 0 {
		return nil, fmt.Errorf("position #%s has no liquidity", tokenID)
	}

	owner, err := s.client.PositionOwner(ctx, tokenID)
	if err != nil {
		return nil, err
	}

	if s.session.HasAddress() && owner != s.session.EVMAddress() {
		return nil, fmt.Errorf("position #%s is owned by %s, not by %s", tokenID, owner.Hex(), s.session.AddressHex())
	}

	return position, nil
}

func (s *Strategy) mint(ctx context.Context, market Market, pool *v3.Pool) (*v3.Position, uint64, error) {
	req, err := s.mintRequest(market, pool)
	if err != nil {
		return nil, 0, err
	}

	plan, err := s.client.PlanMint(ctx, req)
	if err != nil {
		return nil, 0, err
	}

	base, quote := market.orient(plan.Amount0, plan.Amount1)
	log.Infof("%s: no position yet, minting %s %s + %s %s at price %.8f, ticks [%d, %d]", market,
		market.Base.FormatRaw(base), market.Base.Symbol, market.Quote.FormatRaw(quote), market.Quote.Symbol,
		market.price(plan.Pool.SqrtPriceX96), req.TickLower, req.TickUpper)

	if s.DryRun {
		return nil, 0, nil
	}

	result, err := s.client.Mint(ctx, req)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to mint: %w", err)
	}

	base, quote = market.orient(result.Amount0, result.Amount1)
	notifyf("%s: opened position #%s with %s %s + %s %s, %s", market, result.TokenID,
		market.Base.FormatRaw(base), market.Base.Symbol, market.Quote.FormatRaw(quote), market.Quote.Symbol,
		s.session.EVMChain().TxURL(result.Tx.Hash.Hex()))

	return &v3.Position{
		TokenID:   result.TokenID,
		Token0:    pool.Token0,
		Token1:    pool.Token1,
		Fee:       pool.Fee,
		TickLower: req.TickLower,
		TickUpper: req.TickUpper,
		Liquidity: result.Liquidity,
	}, result.Tx.BlockNumber, nil
}

func (s *Strategy) mintRequest(market Market, pool *v3.Pool) (v3.MintRequest, error) {
	lower, upper := s.LowerPrice, s.UpperPrice
	if s.RangePercent > 0 {
		spot := market.price(pool.SqrtPriceX96)
		lower = spot * (1 - s.RangePercent/100)
		upper = spot * (1 + s.RangePercent/100)
	}

	req := v3.MintRequest{Pool: pool.Address, SlippageBps: s.SlippageBps}

	var err error

	req.TickLower, req.TickUpper, err = v3.RangeTicks(
		lower, upper, market.BaseIsToken0, market.Base.Decimals, market.Quote.Decimals, pool.TickSpacing)
	if err != nil {
		return req, err
	}

	base, err := token.ToRawTruncated(s.BaseAmount, market.Base.Decimals)
	if err != nil {
		return req, err
	}

	quote, err := token.ToRawTruncated(s.QuoteAmount, market.Quote.Decimals)
	if err != nil {
		return req, err
	}

	// orient is its own inverse
	req.Amount0, req.Amount1 = market.orient(base, quote)

	return req, nil
}

func (s *Strategy) setupTracker(market Market, pool *v3.Pool, position *v3.Position) error {
	lower, upper, err := position.SqrtRange()
	if err != nil {
		return err
	}

	chain := s.session.EVMChain()

	s.tracker = &tracker{
		market:    market,
		pool:      pool.Address,
		manager:   s.client.PositionManagerAddress(),
		fee:       pool.Fee,
		sqrtLower: lower,
		sqrtUpper: upper,
		txURL:     chain.TxURL,
	}

	s.tracker.onFill = append(s.tracker.onFill, func(f *Fill) {
		notifyf("%s", f)
	})
	s.tracker.onFill = append(s.tracker.onFill, s.fillCallbacks...)

	s.tracker.onLiquidityChange = append(s.tracker.onLiquidityChange, func(liquidity *big.Int) {
		notifyf("%s: the liquidity of position #%s is now %s", market, position.TokenID, liquidity)
	})

	s.tracker.onRangeChange = append(s.tracker.onRangeChange, func(inRange bool) {
		status := "left the range, the position stopped trading"
		if inRange {
			status = "is back in the range"
		}

		notifyf("%s: the price %.8f %s [%.8f, %.8f]", market,
			market.price(s.tracker.state.SqrtPriceX96), status, s.lowerPrice(), s.upperPrice())
	})

	return nil
}

func (s *Strategy) lowerPrice() float64 {
	return min(s.tracker.market.price(s.tracker.sqrtLower), s.tracker.market.price(s.tracker.sqrtUpper))
}

func (s *Strategy) upperPrice() float64 {
	return max(s.tracker.market.price(s.tracker.sqrtLower), s.tracker.market.price(s.tracker.sqrtUpper))
}

// startBeforeMint starts at the block before the mint, with no liquidity. The
// mint's own event then adds it in the right place among the swaps of its block.
func (s *Strategy) startBeforeMint(ctx context.Context, tokenID *big.Int, mintedAt uint64) error {
	return s.snapshot(ctx, tokenID, mintedAt-1, new(big.Int), Totals{})
}

// resume continues from the persisted state when the blocks since then can
// still be read, and from the current state of the chain otherwise.
func (s *Strategy) resume(ctx context.Context, tokenID *big.Int) error {
	head, err := s.reader.BlockNumber(ctx)
	if err != nil {
		return err
	}

	var totals Totals

	if s.State != nil && s.State.TokenID != nil && s.State.TokenID.Cmp(tokenID) == 0 {
		totals = s.State.Totals

		reason, err := s.whyNotContinue(ctx, head)
		if err != nil {
			return err
		}

		if reason == "" {
			s.tracker.state = *s.State
			log.Infof("continuing after block %d, %d blocks behind the head", s.State.BlockNumber, head-min(head, s.State.BlockNumber))

			return nil
		}

		notifyf("%s: the fills since block %d are not counted: %s",
			s.tracker.market, s.State.BlockNumber, reason)
	}

	block := head - min(head, uint64(s.Confirmations)) //nolint:gosec // validated

	position, err := s.client.Position(ctx, tokenID, new(big.Int).SetUint64(block))
	if err != nil {
		return err
	}

	return s.snapshot(ctx, tokenID, block, position.Liquidity, totals)
}

// whyNotContinue returns why the blocks after the persisted state cannot be
// replayed, or an empty string when they can.
func (s *Strategy) whyNotContinue(ctx context.Context, head uint64) (string, error) {
	state := s.State

	if state.SqrtPriceX96 == nil || state.Liquidity == nil {
		return "the saved state is incomplete", nil
	}

	if head > state.BlockNumber && head-state.BlockNumber > s.MaxBackfillBlocks {
		return fmt.Sprintf("%d blocks were missed, more than maxBackfillBlocks", head-state.BlockNumber), nil
	}

	block, err := s.reader.BlockByNumber(ctx, new(big.Int).SetUint64(state.BlockNumber), false)
	if err != nil {
		return "", fmt.Errorf("failed to read block %d: %w", state.BlockNumber, err)
	}

	if block.Hash != state.BlockHash {
		return "that block was reorged away", nil
	}

	return "", nil
}

func (s *Strategy) snapshot(
	ctx context.Context, tokenID *big.Int, number uint64, liquidity *big.Int, totals Totals,
) error {
	at := new(big.Int).SetUint64(number)

	block, err := s.reader.BlockByNumber(ctx, at, false)
	if err != nil {
		return fmt.Errorf("failed to read block %d: %w", number, err)
	}

	sqrtPrice, err := s.client.SqrtPriceAt(ctx, s.tracker.pool, at)
	if err != nil {
		return err
	}

	s.tracker.undos = nil
	s.tracker.state = State{
		TokenID:      tokenID,
		BlockNumber:  number,
		BlockHash:    block.Hash,
		SqrtPriceX96: sqrtPrice,
		Liquidity:    liquidity,
		Totals:       totals,
	}
	s.publishState()

	return nil
}

// publishState makes the tracker's state the one that is persisted.
func (s *Strategy) publishState() {
	state := s.tracker.state
	s.State = &state
}

// follow runs the block stream until ctx is done, starting over when it stops.
func (s *Strategy) follow(ctx context.Context) {
	for {
		err := s.runStream(ctx)
		if ctx.Err() != nil {
			return
		}

		log.WithError(err).Errorf("the block stream stopped, restarting in %s", restartDelay)
		notifyf("%s: the block stream stopped, restarting: %v", s.tracker.market, err)

		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(restartDelay):
			}

			err := s.resume(ctx, s.tracker.state.TokenID)
			if err == nil {
				break
			}

			log.WithError(err).Errorf("failed to resume, retrying in %s", restartDelay)
		}
	}
}

func (s *Strategy) runStream(ctx context.Context) error {
	st, err := s.session.NewStream(stream.Config{
		FromBlock:     s.tracker.state.BlockNumber + 1,
		Confirmations: s.Confirmations,
		Logs: &stream.LogFilter{
			Addresses: []common.Address{s.tracker.pool, s.tracker.manager},
			Topics:    [][]common.Hash{append(v3.SwapTopics(), v3.LiquidityTopics()...)},
		},
	})
	if err != nil {
		return err
	}

	s.tracker.maxDepth = uint64(st.Config().MaxReorgDepth) //nolint:gosec // the stream makes it positive
	s.tracker.undos = nil

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	lastSync := time.Now()

	st.OnBlock(func(block *stream.Block) {
		// a failed block must not be skipped: every later fill depends on it
		if context.Cause(ctx) != nil {
			return
		}

		changed, err := s.tracker.handleBlock(block)
		if err != nil {
			cancel(err)
			return
		}

		s.publishState()

		if changed || time.Since(lastSync) >= syncInterval {
			bbgo.Sync(ctx, s)
			lastSync = time.Now()
		}
	})

	st.OnReorg(func(reorg stream.Reorg) {
		if context.Cause(ctx) != nil {
			return
		}

		reverted := s.tracker.handleReorg(reorg)
		s.publishState()
		bbgo.Sync(ctx, s)

		log.Warnf("%d blocks after %s were reorged away", len(reorg.Removed), reorg.Ancestor)

		if reverted > 0 {
			notifyf("%s: a reorg took back the last %d fills", s.tracker.market, reverted)
		}
	})

	err = st.Run(ctx)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}

	return err
}
