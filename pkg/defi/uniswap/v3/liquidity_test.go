package v3

import (
	"math"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bigOf(t *testing.T, s string) *big.Int {
	t.Helper()

	n, ok := new(big.Int).SetString(s, 10)
	require.True(t, ok)

	return n
}

func ratioAt(t *testing.T, tick int32) *big.Int {
	t.Helper()

	ratio, err := SqrtRatioAtTick(tick)
	require.NoError(t, err)

	return ratio
}

// the vectors of Uniswap's own TickMath tests
func TestSqrtRatioAtTick(t *testing.T) {
	for tick, expected := range map[int32]string{
		MinTick: "4295128739",
		MaxTick: "1461446703485210103287273052203988822378723970342",
		0:       "79228162514264337593543950336",
		50:      "79426470787362580746886972461",
		-50:     "79030349367926598376800521322",
		100:     "79625275426524748796330556128",
		250000:  "21246587762933397357449903968194344",
		-250000: "295440463448801648376846",
		500000:  "5697689776495288729098254600827762987878",
		738203:  "847134979253254120489401328389043031315994541",
	} {
		assert.Equal(t, expected, ratioAt(t, tick).String(), "tick %d", tick)
	}

	_, err := SqrtRatioAtTick(MaxTick + 1)
	assert.Error(t, err)

	_, err = SqrtRatioAtTick(MinTick - 1)
	assert.Error(t, err)
}

func TestTickAtSqrtRatio(t *testing.T) {
	for _, tick := range []int32{MinTick, -250000, -1, 0, 1, 50, 738203, MaxTick - 1} {
		ratio := ratioAt(t, tick)

		got, err := TickAtSqrtRatio(ratio)
		require.NoError(t, err)
		assert.Equal(t, tick, got)

		// one unit below the ratio belongs to the tick below
		if tick > MinTick {
			got, err = TickAtSqrtRatio(new(big.Int).Sub(ratio, big.NewInt(1)))
			require.NoError(t, err)
			assert.Equal(t, tick-1, got)
		}
	}

	_, err := TickAtSqrtRatio(ratioAt(t, MaxTick))
	assert.Error(t, err)
}

func TestRangeTicks(t *testing.T) {
	// 1.0001^±953 is about 1.1 and 0.909
	lower, upper, err := RangeTicks(1/1.1, 1.1, true, 18, 18, 10)
	require.NoError(t, err)
	assert.Equal(t, int32(-960), lower)
	assert.Equal(t, int32(960), upper)

	// the same range seen from the other token is mirrored
	l0, u0, err := RangeTicks(400, 500, true, 18, 18, 10)
	require.NoError(t, err)
	l1, u1, err := RangeTicks(400, 500, false, 18, 18, 10)
	require.NoError(t, err)
	assert.Equal(t, -u0, l1)
	assert.Equal(t, -l0, u1)

	// the decimals shift the pool's raw price
	lower, _, err = RangeTicks(1500, 2000, true, 18, 6, 10)
	require.NoError(t, err)
	assert.InDelta(t, math.Log(1500e-12)/math.Log(1.0001), float64(lower), 10)

	for _, bad := range [][2]float64{{0, 1}, {2, 1}, {-1, 1}, {1, 1}, {math.NaN(), 1}, {1, math.Inf(1)}} {
		_, _, err = RangeTicks(bad[0], bad[1], true, 18, 18, 10)
		assert.Error(t, err, "%v", bad)
	}
}

func TestLiquidityRoundTrip(t *testing.T) {
	lower, upper := ratioAt(t, -1000), ratioAt(t, 1000)
	one := bigOf(t, "1000000000000000000")

	cases := map[string]struct {
		tick       int32
		has0, has1 bool
	}{
		"below the range": {-2000, true, false},
		"in range":        {200, true, true},
		"above the range": {2000, false, true},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			price := ratioAt(t, c.tick)
			liquidity := LiquidityForAmounts(price, lower, upper, one, one)
			require.Positive(t, liquidity.Sign())

			amount0, amount1 := AmountsForLiquidity(price, lower, upper, liquidity)
			assert.Equal(t, c.has0, amount0.Sign() > 0)
			assert.Equal(t, c.has1, amount1.Sign() > 0)
			assert.LessOrEqual(t, amount0.Cmp(one), 0, "never more than what was offered")
			assert.LessOrEqual(t, amount1.Cmp(one), 0)

			// one side is used up
			used := amount0
			if amount1.Cmp(amount0) > 0 {
				used = amount1
			}
			assert.LessOrEqual(t, new(big.Int).Sub(one, used).Int64(), int64(100))
		})
	}
}

// simulateSwap moves the price of a pool in which the only liquidity is the
// given positions, and returns the event the pool would emit.
func simulateSwap(before, after *big.Int, fee int64, positions ...*Position) *SwapEvent {
	event := &SwapEvent{
		Pool: common.Address{1}, SqrtPriceX96: after,
		Amount0: new(big.Int), Amount1: new(big.Int),
		ProtocolFee0: new(big.Int), ProtocolFee1: new(big.Int),
	}

	for _, p := range positions {
		a0, a1, _ := p.Amounts(before)
		b0, b1, _ := p.Amounts(after)
		event.Amount0.Add(event.Amount0, b0.Sub(b0, a0))
		event.Amount1.Add(event.Amount1, b1.Sub(b1, a1))
	}

	// the event includes the fee on the input side
	for _, amount := range []*big.Int{event.Amount0, event.Amount1} {
		if amount.Sign() > 0 {
			amount.Mul(amount, big.NewInt(1e6)).Div(amount, big.NewInt(1e6-fee))
		}
	}

	return event
}

func fillOf(t *testing.T, event *SwapEvent, before *big.Int, p *Position) PositionFill {
	t.Helper()

	lower, upper, err := p.SqrtRange()
	require.NoError(t, err)

	return FillOf(event, before, lower, upper, p.Liquidity, FeeTier500)
}

func TestFillOf(t *testing.T) {
	liquidity := bigOf(t, "5000000000000000000000")
	ours := &Position{TickLower: -100, TickUpper: 100, Liquidity: liquidity}
	theirs := &Position{TickLower: -1000, TickUpper: 1000, Liquidity: new(big.Int).Mul(liquidity, big.NewInt(3))}

	t.Run("alone in the pool the whole swap is ours", func(t *testing.T) {
		before, after := ratioAt(t, 0), ratioAt(t, 50)
		event := simulateSwap(before, after, 500, ours)
		fill := fillOf(t, event, before, ours)

		// the price of token0 went up: token0 was bought from us
		assert.Negative(t, fill.Amount0.Sign())
		assert.Positive(t, fill.Amount1.Sign())
		assert.Equal(t, event.Amount0, fill.Amount0)

		// what we received plus the fee is all that went into the pool
		total := new(big.Int).Add(fill.Amount1, fill.Fee1)
		assert.InDelta(t, 0, new(big.Int).Sub(event.Amount1, total).Int64(), 2)
		assert.Zero(t, fill.Fee0.Sign())
	})

	t.Run("the shares of all positions add up", func(t *testing.T) {
		// leaves our range on the way
		before, after := ratioAt(t, 20), ratioAt(t, -500)
		event := simulateSwap(before, after, 500, ours, theirs)

		a, b := fillOf(t, event, before, ours), fillOf(t, event, before, theirs)
		assert.InDelta(t, 0, new(big.Int).Sub(event.Amount1, new(big.Int).Add(a.Amount1, b.Amount1)).Int64(), 2)

		in := new(big.Int).Add(a.Amount0, a.Fee0)
		in.Add(in, b.Amount0).Add(in, b.Fee0)
		assert.InDelta(t, 0, new(big.Int).Sub(event.Amount0, in).Int64(), 4)

		// ours stops at the end of the range
		stop := fillOf(t, simulateSwap(before, ratioAt(t, -100), 500, ours), before, ours)
		assert.Equal(t, stop.Amount0, a.Amount0)
		assert.Equal(t, stop.Amount1, a.Amount1)
	})

	t.Run("outside of the range nothing is ours", func(t *testing.T) {
		before := ratioAt(t, 200)
		assert.True(t, fillOf(t, simulateSwap(before, ratioAt(t, 700), 500, theirs), before, ours).Empty())
	})

	t.Run("jumping over the range trades all of it", func(t *testing.T) {
		before, after := ratioAt(t, -500), ratioAt(t, 500)
		fill := fillOf(t, simulateSwap(before, after, 500, ours, theirs), before, ours)

		held0, _, err := ours.Amounts(before)
		require.NoError(t, err)
		_, held1, err := ours.Amounts(after)
		require.NoError(t, err)

		assert.Equal(t, held0, new(big.Int).Neg(fill.Amount0))
		assert.Equal(t, held1, fill.Amount1)
	})

	t.Run("the protocol's cut is not ours", func(t *testing.T) {
		before, after := ratioAt(t, 0), ratioAt(t, 50)
		event := simulateSwap(before, after, 500, ours)
		gross := fillOf(t, event, before, ours).Fee1

		// 33%, as PancakeSwap takes
		event.ProtocolFee1 = new(big.Int).Div(new(big.Int).Mul(event.Amount1, big.NewInt(500*33)), big.NewInt(1e8))
		net := fillOf(t, event, before, ours).Fee1

		ratio, _ := new(big.Float).Quo(new(big.Float).SetInt(net), new(big.Float).SetInt(gross)).Float64()
		assert.InDelta(t, 0.67, ratio, 1e-9)
	})
}
