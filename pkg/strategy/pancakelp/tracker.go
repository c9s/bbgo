package pancakelp

import (
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"

	"github.com/c9s/bbgo/pkg/chain/evm/stream"
	v3 "github.com/c9s/bbgo/pkg/defi/uniswap/v3"
	"github.com/c9s/bbgo/pkg/types"
)

// State is everything needed to continue after a restart. The amounts are raw
// base units.
//
// The big.Int fields are never modified in place, so a shallow copy is a
// snapshot.
type State struct {
	TokenID *big.Int `json:"tokenId"`

	// BlockNumber and BlockHash are the last processed block.
	BlockNumber uint64      `json:"blockNumber"`
	BlockHash   common.Hash `json:"blockHash"`

	// SqrtPriceX96 and Liquidity are the pool price and the liquidity of the
	// position after that block.
	SqrtPriceX96 *big.Int `json:"sqrtPriceX96"`
	Liquidity    *big.Int `json:"liquidity"`

	Totals Totals `json:"totals"`
}

// Totals accumulates the fills of one position.
type Totals struct {
	Fills int `json:"fills"`

	BaseBought  *big.Int `json:"baseBought,omitempty"`
	BaseSold    *big.Int `json:"baseSold,omitempty"`
	QuoteBought *big.Int `json:"quoteBought,omitempty"`
	QuoteSold   *big.Int `json:"quoteSold,omitempty"`

	BaseFee  *big.Int `json:"baseFee,omitempty"`
	QuoteFee *big.Int `json:"quoteFee,omitempty"`
}

func (t Totals) add(f *Fill) Totals {
	t.Fills++

	if f.Side == types.SideTypeBuy {
		t.BaseBought = sum(t.BaseBought, f.BaseAmount)
		t.QuoteSold = sum(t.QuoteSold, f.QuoteAmount)
		t.BaseFee = sum(t.BaseFee, f.FeeAmount)
	} else {
		t.BaseSold = sum(t.BaseSold, f.BaseAmount)
		t.QuoteBought = sum(t.QuoteBought, f.QuoteAmount)
		t.QuoteFee = sum(t.QuoteFee, f.FeeAmount)
	}

	return t
}

func (t Totals) describe(m Market) string {
	base := func(v *big.Int) string { return m.Base.FormatRaw(sum(v, nil)) + " " + m.Base.Symbol }
	quote := func(v *big.Int) string { return m.Quote.FormatRaw(sum(v, nil)) + " " + m.Quote.Symbol }

	return fmt.Sprintf("%d fills, bought %s for %s, sold %s for %s, fees ~%s + ~%s",
		t.Fills, base(t.BaseBought), quote(t.QuoteSold), base(t.BaseSold), quote(t.QuoteBought),
		base(t.BaseFee), quote(t.QuoteFee))
}

func sum(a, b *big.Int) *big.Int {
	out := new(big.Int)
	if a != nil {
		out.Add(out, a)
	}

	if b != nil {
		out.Add(out, b)
	}

	return out
}

// undo is the state before a block that changed it.
type undo struct {
	number uint64
	before State
}

// tracker turns the blocks of the chain into the fills of one position. It has
// no I/O of its own and must be fed every block in order: the price before a
// swap is only known from the swap before it.
type tracker struct {
	market  Market
	pool    common.Address
	manager common.Address
	fee     uint32

	sqrtLower *big.Int
	sqrtUpper *big.Int

	txURL func(hash string) string

	state State

	// undos holds the blocks that may still be reorged away, oldest first
	undos    []undo
	maxDepth uint64

	onFill            []func(f *Fill)
	onLiquidityChange []func(liquidity *big.Int)
	onRangeChange     []func(inRange bool)
}

func (t *tracker) inRange(sqrtPrice *big.Int) bool {
	return sqrtPrice.Cmp(t.sqrtLower) >= 0 && sqrtPrice.Cmp(t.sqrtUpper) < 0
}

// handleBlock applies the logs of one block. It reports whether the state
// changed other than moving to the next block.
func (t *tracker) handleBlock(block *stream.Block) (changed bool, err error) {
	before := t.state

	// callbacks run once the whole block is applied, so that a block failing
	// halfway reports nothing and can be handled again
	var events []func()

	for i := range block.Logs {
		event, applied, err := t.handleLog(block, &block.Logs[i])
		if err != nil {
			t.state = before
			return false, fmt.Errorf("failed to handle log %d of block %d: %w", block.Logs[i].Index, block.Number(), err)
		}

		changed = changed || applied

		if event != nil {
			events = append(events, event)
		}
	}

	if t.inRange(before.SqrtPriceX96) != t.inRange(t.state.SqrtPriceX96) && t.state.Liquidity.Sign() > 0 {
		inRange := t.inRange(t.state.SqrtPriceX96)
		events = append(events, func() {
			for _, cb := range t.onRangeChange {
				cb(inRange)
			}
		})
	}

	t.state.BlockNumber = block.Number()
	t.state.BlockHash = block.Hash

	if changed {
		t.undos = append(t.undos, undo{number: block.Number(), before: before})
	}

	for len(t.undos) > 0 && t.undos[0].number+t.maxDepth < block.Number() {
		t.undos = t.undos[1:]
	}

	for _, event := range events {
		event()
	}

	return changed, nil
}

func (t *tracker) handleLog(block *stream.Block, entry *ethtypes.Log) (event func(), applied bool, err error) {
	if entry.Address == t.pool && v3.IsSwapLog(entry) {
		return t.handleSwap(block, entry)
	}

	change, ok, err := v3.DecodeLiquidityChange(entry, t.manager)
	if err != nil {
		return nil, false, err
	}

	if !ok || change.TokenID.Cmp(t.state.TokenID) != 0 {
		return nil, false, nil
	}

	liquidity := new(big.Int).Add(t.state.Liquidity, change.Delta)
	if liquidity.Sign() < 0 {
		return nil, false, fmt.Errorf("the liquidity of position #%s would become negative", t.state.TokenID)
	}

	t.state.Liquidity = liquidity

	return func() {
		for _, cb := range t.onLiquidityChange {
			cb(liquidity)
		}
	}, true, nil
}

func (t *tracker) handleSwap(block *stream.Block, entry *ethtypes.Log) (event func(), applied bool, err error) {
	swap, err := v3.DecodeSwap(entry)
	if err != nil {
		return nil, false, err
	}

	share := v3.FillOf(swap, t.state.SqrtPriceX96, t.sqrtLower, t.sqrtUpper, t.state.Liquidity, t.fee)
	t.state.SqrtPriceX96 = swap.SqrtPriceX96

	if share.Empty() {
		return nil, true, nil
	}

	fill := newFill(t.market, share)
	fill.Time = time.Unix(int64(block.Time()), 0) //nolint:gosec // seconds since 1970
	fill.Block = block.Number()
	fill.TxHash = entry.TxHash
	fill.LogIndex = entry.Index
	fill.TxURL = t.txURL(entry.TxHash.Hex())

	t.state.Totals = t.state.Totals.add(fill)

	return func() {
		for _, cb := range t.onFill {
			cb(fill)
		}
	}, true, nil
}

// handleReorg takes back every block after the common ancestor and returns how
// many fills went with them.
func (t *tracker) handleReorg(reorg stream.Reorg) (revertedFills int) {
	fills := t.state.Totals.Fills

	for len(t.undos) > 0 {
		last := t.undos[len(t.undos)-1]
		if last.number <= reorg.Ancestor.Number {
			break
		}

		t.state = last.before
		t.undos = t.undos[:len(t.undos)-1]
	}

	t.state.BlockNumber = reorg.Ancestor.Number
	t.state.BlockHash = reorg.Ancestor.Hash

	return fills - t.state.Totals.Fills
}
