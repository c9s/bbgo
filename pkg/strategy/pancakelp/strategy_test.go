package pancakelp

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/chain/evm"
	"github.com/c9s/bbgo/pkg/chain/evm/stream"
	"github.com/c9s/bbgo/pkg/chain/evm/token"
	v3 "github.com/c9s/bbgo/pkg/defi/uniswap/v3"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

const (
	baseSymbol  = "WBNB"
	quoteSymbol = "USDT"
)

var (
	quoteToken = token.Token{Address: common.HexToAddress("0x33"), Symbol: quoteSymbol, Decimals: 18}
	baseToken  = token.Token{Address: common.HexToAddress("0xae"), Symbol: baseSymbol, Decimals: 18}

	poolAddress    = common.HexToAddress("0x500")
	managerAddress = common.HexToAddress("0xf04")
	userAddress    = common.HexToAddress("0x1111")
)

func sqrtAt(t *testing.T, tick int32) *big.Int {
	t.Helper()

	ratio, err := v3.SqrtRatioAtTick(tick)
	require.NoError(t, err)

	return ratio
}

func ether(n int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(n), big.NewInt(1e18))
}

func swapLog(t *testing.T, to *big.Int) ethtypes.Log {
	t.Helper()

	data, err := v3.PoolABI().Events["Swap"].Inputs.NonIndexed().Pack(
		big.NewInt(0), big.NewInt(0), to, big.NewInt(1), big.NewInt(0))
	require.NoError(t, err)

	return ethtypes.Log{
		Address: poolAddress, TxHash: common.HexToHash("0xabc"), Data: data,
		Topics: []common.Hash{v3.SwapTopics()[0], {}, {}},
	}
}

func liquidityLog(t *testing.T, tokenID int64, delta *big.Int) ethtypes.Log {
	t.Helper()

	uint256, err := abi.NewType("uint256", "", nil)
	require.NoError(t, err)

	data, err := abi.Arguments{{Type: uint256}, {Type: uint256}, {Type: uint256}}.Pack(
		new(big.Int).Abs(delta), big.NewInt(0), big.NewInt(0))
	require.NoError(t, err)

	topic := v3.LiquidityTopics()[0]
	if delta.Sign() < 0 {
		topic = v3.LiquidityTopics()[1]
	}

	return ethtypes.Log{
		Address: managerAddress, Data: data, Topics: []common.Hash{topic, common.BigToHash(big.NewInt(tokenID))},
	}
}

func hashOf(number uint64) common.Hash {
	return common.BigToHash(new(big.Int).SetUint64(number + 0xb10c))
}

func blockOf(number uint64, logs ...ethtypes.Log) *stream.Block {
	return &stream.Block{
		Block: &evm.Block{
			Hash:   hashOf(number),
			Header: &ethtypes.Header{Number: new(big.Int).SetUint64(number), Time: 1_700_000_000 + number},
		},
		Logs: logs,
	}
}

// newTestTracker follows position #7 in ticks [-100, 100], quote being token0
// as in the WBNB/USDT pool.
func newTestTracker(t *testing.T) (*tracker, *[]*Fill) {
	t.Helper()

	tr := &tracker{
		market: Market{Base: baseToken, Quote: quoteToken},
		pool:   poolAddress, manager: managerAddress, fee: 500,
		sqrtLower: sqrtAt(t, -100), sqrtUpper: sqrtAt(t, 100),
		txURL:    func(hash string) string { return hash },
		maxDepth: 64,
		state: State{
			TokenID: big.NewInt(7), BlockNumber: 100,
			SqrtPriceX96: sqrtAt(t, 0), Liquidity: ether(1000),
		},
	}

	fills := &[]*Fill{}
	tr.onFill = append(tr.onFill, func(f *Fill) { *fills = append(*fills, f) })

	return tr, fills
}

func apply(t *testing.T, tr *tracker, blocks ...*stream.Block) {
	t.Helper()

	for _, b := range blocks {
		_, err := tr.handleBlock(b)
		require.NoError(t, err)
	}
}

func TestTrackerFills(t *testing.T) {
	tr, fills := newTestTracker(t)

	// the pool price is base per quote here, so a rising tick is a falling
	// WBNB: the pool, and so the position, bought WBNB
	apply(t, tr, blockOf(101, swapLog(t, sqrtAt(t, 50))), blockOf(102), blockOf(103, swapLog(t, sqrtAt(t, 0))))
	require.Len(t, *fills, 2)

	buy, sell := (*fills)[0], (*fills)[1]
	assert.Equal(t, types.SideTypeBuy, buy.Side)
	assert.Equal(t, baseSymbol, buy.FeeToken.Symbol, "the fee is earned in what came in")
	assert.Equal(t, uint64(101), buy.Block)
	assert.InDelta(t, 1/1.0025, buy.Price(), 1e-4)
	assert.Positive(t, buy.FeeAmount.Sign())

	assert.Equal(t, types.SideTypeSell, sell.Side)
	assert.Equal(t, quoteSymbol, sell.FeeToken.Symbol)
	assert.Equal(t, buy.BaseAmount, sell.BaseAmount, "the price went back to where it was")

	assert.Equal(t, 2, tr.state.Totals.Fills)
	assert.Equal(t, buy.BaseAmount, tr.state.Totals.BaseBought)
	assert.Equal(t, uint64(103), tr.state.BlockNumber)
	assert.Contains(t, buy.String(), "WBNB/USDT BUY")
}

func TestTrackerLeavesTheRange(t *testing.T) {
	tr, fills := newTestTracker(t)

	var ranges []bool
	tr.onRangeChange = append(tr.onRangeChange, func(in bool) { ranges = append(ranges, in) })

	apply(t, tr,
		blockOf(101, swapLog(t, sqrtAt(t, 500))),
		blockOf(102, swapLog(t, sqrtAt(t, 700))), // not ours
		blockOf(103, swapLog(t, sqrtAt(t, 50))),
	)

	require.Len(t, *fills, 2)
	assert.Equal(t, []bool{false, true}, ranges)

	// going out traded only up to the end of the range, tick 100
	_, held := v3.AmountsForLiquidity(sqrtAt(t, 100), sqrtAt(t, 0), sqrtAt(t, 100), ether(1000))
	assert.InDelta(t, 0, new(big.Int).Sub(held, (*fills)[0].BaseAmount).Int64(), 2)
}

func TestTrackerFollowsTheLiquidity(t *testing.T) {
	tr, fills := newTestTracker(t)
	tr.state.Liquidity = new(big.Int)

	// the swap before the mint in the same block is not ours, the one after is
	apply(t, tr, blockOf(101,
		swapLog(t, sqrtAt(t, 10)),
		liquidityLog(t, 8, ether(5)), // someone else's position
		liquidityLog(t, 7, ether(1000)),
		swapLog(t, sqrtAt(t, 20)),
	))
	require.Len(t, *fills, 1)
	assert.Equal(t, ether(1000), tr.state.Liquidity)

	// withdrawn from outside
	apply(t, tr, blockOf(102, liquidityLog(t, 7, new(big.Int).Neg(ether(1000))), swapLog(t, sqrtAt(t, 30))))
	assert.Len(t, *fills, 1)
	assert.Zero(t, tr.state.Liquidity.Sign())
}

func TestTrackerReorg(t *testing.T) {
	tr, fills := newTestTracker(t)

	apply(t, tr, blockOf(101, swapLog(t, sqrtAt(t, 10))))
	kept := tr.state

	apply(t, tr,
		blockOf(102),
		blockOf(103, swapLog(t, sqrtAt(t, 40))),
		blockOf(104, liquidityLog(t, 7, ether(1)), swapLog(t, sqrtAt(t, 60))),
	)
	require.Equal(t, 3, tr.state.Totals.Fills)

	assert.Equal(t, 2, tr.handleReorg(stream.Reorg{Ancestor: stream.BlockRef{Number: 102, Hash: hashOf(102)}}))
	assert.Equal(t, uint64(102), tr.state.BlockNumber)
	assert.Equal(t, kept.SqrtPriceX96, tr.state.SqrtPriceX96)
	assert.Equal(t, kept.Liquidity, tr.state.Liquidity)
	assert.Equal(t, kept.Totals, tr.state.Totals)

	// the replacement block continues from the restored price
	apply(t, tr, blockOf(103, swapLog(t, sqrtAt(t, 0))))
	last := (*fills)[len(*fills)-1]
	assert.Equal(t, types.SideTypeSell, last.Side)
}

func TestTrackerRollsBackAFailedBlock(t *testing.T) {
	tr, fills := newTestTracker(t)
	before := tr.state

	broken := swapLog(t, sqrtAt(t, 20))
	broken.Data = broken.Data[:32]

	_, err := tr.handleBlock(blockOf(101, swapLog(t, sqrtAt(t, 10)), broken))
	assert.Error(t, err)
	assert.Equal(t, before, tr.state)
	assert.Empty(t, *fills, "a block that failed halfway reports nothing")
}

func TestStateSurvivesJSON(t *testing.T) {
	tr, _ := newTestTracker(t)
	apply(t, tr, blockOf(101, swapLog(t, sqrtAt(t, 50))))

	data, err := json.Marshal(tr.state)
	require.NoError(t, err)

	var out State
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, tr.state, out, "the prices do not fit in a float64")
}

// fakeClient is a pool with some positions, and a chain whose head is block 1000.
type fakeClient struct {
	positions []*v3.Position
	minted    []v3.MintRequest
	head      uint64
}

func (f *fakeClient) PoolOf(context.Context, common.Address, common.Address, uint32) (*v3.Pool, error) {
	return testPool(), nil
}

func (f *fakeClient) Position(_ context.Context, id, _ *big.Int) (*v3.Position, error) {
	for _, p := range f.positions {
		if p.TokenID.Cmp(id) == 0 {
			return p, nil
		}
	}

	return nil, assert.AnError
}

func (f *fakeClient) PositionOwner(context.Context, *big.Int) (common.Address, error) {
	return userAddress, nil
}

func (f *fakeClient) PositionsOf(context.Context, common.Address) ([]*v3.Position, error) {
	return f.positions, nil
}

func (f *fakeClient) SqrtPriceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	return new(big.Int).Set(v3.Q96), nil
}

func (f *fakeClient) PlanMint(_ context.Context, req v3.MintRequest) (*v3.MintPlan, error) {
	return &v3.MintPlan{Request: req, Pool: testPool(), Amount0: req.Amount0, Amount1: req.Amount1}, nil
}

func (f *fakeClient) Mint(_ context.Context, req v3.MintRequest) (*v3.MintResult, error) {
	f.minted = append(f.minted, req)

	return &v3.MintResult{
		TokenID: big.NewInt(99), Liquidity: ether(1), Amount0: req.Amount0, Amount1: req.Amount1,
		Tx: &evm.TxResult{BlockNumber: 900},
	}, nil
}

func (f *fakeClient) PositionManagerAddress() common.Address { return managerAddress }

func (f *fakeClient) BlockNumber(context.Context) (uint64, error) { return f.head, nil }

func (f *fakeClient) BlockByNumber(_ context.Context, number *big.Int, _ bool) (*evm.Block, error) {
	return blockOf(number.Uint64()).Block, nil
}

func testPool() *v3.Pool {
	return &v3.Pool{
		Address: poolAddress, Token0: quoteToken.Address, Token1: baseToken.Address,
		Fee: 500, TickSpacing: 10, SqrtPriceX96: new(big.Int).Set(v3.Q96),
	}
}

func positionOf(id int64, liquidity *big.Int) *v3.Position {
	return &v3.Position{
		TokenID: big.NewInt(id), Token0: quoteToken.Address, Token1: baseToken.Address,
		Fee: 500, TickLower: -100, TickUpper: 100, Liquidity: liquidity,
	}
}

func newTestStrategy(ctx context.Context, t *testing.T, client *fakeClient) *Strategy {
	t.Helper()

	client.head = 1000

	s := &Strategy{
		ChainSession: "test", Base: baseSymbol, Quote: quoteSymbol, Fee: 500,
		BaseAmount: fixedpoint.NewFromFloat(0.5), QuoteAmount: fixedpoint.NewFromFloat(2), RangePercent: 10,
		session: readOnlySession(ctx, t), client: client, reader: client,
	}
	require.NoError(t, s.Defaults())
	require.NoError(t, s.Validate())

	return s
}

// readOnlySession is a session on a node that only knows its chain id.
func readOnlySession(ctx context.Context, t *testing.T) *bbgo.ChainSession {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":"0x61"}`, req.ID)
	}))
	t.Cleanup(server.Close)

	session := bbgo.NewChainSession("bsc-testnet", server.URL)
	session.Address = userAddress.Hex()
	session.PrivateKeyVar = "PANCAKELP_TEST_NO_SUCH_KEY"
	require.NoError(t, session.Init(ctx, "test"))
	t.Cleanup(session.Close)

	return session
}

var testMarket = Market{Base: baseToken, Quote: quoteToken}

func TestFindOrMint(t *testing.T) {
	ctx := context.Background()
	otherPool := positionOf(5, ether(1))
	otherPool.Fee = 2500

	t.Run("mints when there is nothing to take over", func(t *testing.T) {
		client := &fakeClient{positions: []*v3.Position{positionOf(4, new(big.Int)), otherPool}}
		s := newTestStrategy(ctx, t, client)

		position, mintedAt, err := s.findOrMint(ctx, testMarket, testPool())
		require.NoError(t, err)
		assert.Equal(t, int64(99), position.TokenID.Int64())
		assert.Equal(t, uint64(900), mintedAt)

		require.Len(t, client.minted, 1)
		req := client.minted[0]
		assert.Equal(t, ether(2), req.Amount0, "the quote is token0 here")
		assert.Equal(t, big.NewInt(5e17), req.Amount1)

		// ±10% seen from WBNB, on the reciprocal pool price
		assert.InDelta(t, -953, req.TickLower, 10)
		assert.InDelta(t, 1054, req.TickUpper, 10)
	})

	t.Run("a dry run sends nothing", func(t *testing.T) {
		client := &fakeClient{}
		s := newTestStrategy(ctx, t, client)
		s.DryRun = true

		position, _, err := s.findOrMint(ctx, testMarket, testPool())
		require.NoError(t, err)
		assert.Nil(t, position)
		assert.Empty(t, client.minted)
	})

	t.Run("takes over the only position, without any saved state", func(t *testing.T) {
		client := &fakeClient{positions: []*v3.Position{positionOf(7, ether(1)), otherPool}}

		position, mintedAt, err := newTestStrategy(ctx, t, client).findOrMint(ctx, testMarket, testPool())
		require.NoError(t, err)
		assert.Equal(t, int64(7), position.TokenID.Int64())
		assert.Zero(t, mintedAt)
		assert.Empty(t, client.minted)
	})

	t.Run("does not guess between several", func(t *testing.T) {
		client := &fakeClient{positions: []*v3.Position{positionOf(7, ether(1)), positionOf(8, ether(1))}}
		s := newTestStrategy(ctx, t, client)

		_, _, err := s.findOrMint(ctx, testMarket, testPool())
		assert.ErrorContains(t, err, "set tokenId")

		// the saved state settles it, and so does the config
		s.State = &State{TokenID: big.NewInt(8)}
		position, _, err := s.findOrMint(ctx, testMarket, testPool())
		require.NoError(t, err)
		assert.Equal(t, int64(8), position.TokenID.Int64())

		s.TokenID = 7
		position, _, err = s.findOrMint(ctx, testMarket, testPool())
		require.NoError(t, err)
		assert.Equal(t, int64(7), position.TokenID.Int64())
		assert.Empty(t, client.minted)
	})

	t.Run("refuses a configured position it cannot use", func(t *testing.T) {
		s := newTestStrategy(ctx, t, &fakeClient{positions: []*v3.Position{otherPool, positionOf(4, new(big.Int))}})

		s.TokenID = 5
		_, _, err := s.findOrMint(ctx, testMarket, testPool())
		assert.ErrorContains(t, err, "another pool")

		s.TokenID = 4
		_, _, err = s.findOrMint(ctx, testMarket, testPool())
		assert.ErrorContains(t, err, "no liquidity")
	})
}

func TestResume(t *testing.T) {
	ctx := context.Background()
	position := positionOf(7, ether(3))

	saved := func() *State {
		return &State{
			TokenID: big.NewInt(7), BlockNumber: 800, BlockHash: hashOf(800),
			SqrtPriceX96: big.NewInt(12345), Liquidity: ether(2), Totals: Totals{Fills: 4},
		}
	}

	for name, c := range map[string]struct {
		state     func() *State
		wantBlock uint64
		wantFills int
	}{
		"continues":                   {saved, 800, 4},
		"starts fresh without state":  {func() *State { return nil }, 997, 0},
		"another position":            {func() *State { s := saved(); s.TokenID = big.NewInt(6); return s }, 997, 0},
		"the gap is too long":         {func() *State { s := saved(); s.BlockNumber = 10; return s }, 997, 4},
		"the block was reorged away":  {func() *State { s := saved(); s.BlockHash = common.Hash{1}; return s }, 997, 4},
		"the saved price was missing": {func() *State { s := saved(); s.SqrtPriceX96 = nil; return s }, 997, 4},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStrategy(ctx, t, &fakeClient{positions: []*v3.Position{position}})
			s.MaxBackfillBlocks = 500
			s.State = c.state()
			require.NoError(t, s.setupTracker(testMarket, testPool(), position))
			require.NoError(t, s.resume(ctx, position.TokenID))

			state := s.tracker.state
			assert.Equal(t, c.wantBlock, state.BlockNumber)
			assert.Equal(t, c.wantFills, state.Totals.Fills)

			if c.wantBlock == 800 {
				assert.Equal(t, big.NewInt(12345), state.SqrtPriceX96)
				assert.Equal(t, ether(2), state.Liquidity)
			} else {
				assert.Equal(t, v3.Q96, state.SqrtPriceX96)
				assert.Equal(t, ether(3), state.Liquidity)
			}
		})
	}
}

func TestStartBeforeMint(t *testing.T) {
	ctx := context.Background()
	s := newTestStrategy(ctx, t, &fakeClient{})
	require.NoError(t, s.setupTracker(testMarket, testPool(), positionOf(99, ether(1))))
	require.NoError(t, s.startBeforeMint(ctx, big.NewInt(99), 900))

	assert.Equal(t, uint64(899), s.tracker.state.BlockNumber)
	assert.Zero(t, s.tracker.state.Liquidity.Sign(), "the mint event adds it")
	assert.Equal(t, int64(99), s.State.TokenID.Int64())
}

func TestValidate(t *testing.T) {
	valid := Strategy{ChainSession: "x", Base: baseSymbol, Quote: quoteSymbol, Fee: 500, RangePercent: 10}
	assert.NoError(t, valid.Validate())

	for name, change := range map[string]func(s *Strategy){
		"no session":       func(s *Strategy) { s.ChainSession = "" },
		"no fee":           func(s *Strategy) { s.Fee = 0 },
		"no range":         func(s *Strategy) { s.RangePercent = 0 },
		"too wide":         func(s *Strategy) { s.RangePercent = 100 },
		"two ranges":       func(s *Strategy) { s.LowerPrice, s.UpperPrice = 1, 2 },
		"an inverted one":  func(s *Strategy) { s.RangePercent, s.LowerPrice, s.UpperPrice = 0, 2, 1 },
		"negative depth":   func(s *Strategy) { s.Confirmations = -1 },
		"a negative limit": func(s *Strategy) { s.BaseAmount = fixedpoint.NewFromInt(-1) },
	} {
		t.Run(name, func(t *testing.T) {
			s := valid
			change(&s)
			assert.Error(t, s.Validate())
		})
	}
}

func TestExampleConfig(t *testing.T) {
	config, err := bbgo.Load("../../../config/pancakelp.yaml", true)
	require.NoError(t, err)
	require.Len(t, config.CrossExchangeStrategies, 1)

	s, ok := config.CrossExchangeStrategies[0].(*Strategy)
	require.True(t, ok)
	require.NoError(t, s.Defaults())
	require.NoError(t, s.Validate())
	assert.Contains(t, config.ChainSessions, s.ChainSession)
	assert.Equal(t, "0.05", s.BaseAmount.String())
}
