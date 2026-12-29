package v3

import (
	"fmt"
	"math"
	"math/big"
	"sort"
)

// The tick range of a v3 pool: price = 1.0001^tick.
const (
	MinTick int32 = -887272
	MaxTick int32 = 887272
)

var (
	maxUint256 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	maxUint128 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))

	// tickRatios[i] is 1.0001^(-2^i / 2) in Q128, the constants of the
	// contract's TickMath library.
	tickRatios = mustParseHexInts(
		"fffcb933bd6fad37aa2d162d1a594001",
		"fff97272373d413259a46990580e213a",
		"fff2e50f5f656932ef12357cf3c7fdcc",
		"ffe5caca7e10e4e61c3624eaa0941cd0",
		"ffcb9843d60f6159c9db58835c926644",
		"ff973b41fa98c081472e6896dfb254c0",
		"ff2ea16466c96a3843ec78b326b52861",
		"fe5dee046a99a2a811c461f1969c3053",
		"fcbe86c7900a88aedcffc83b479aa3a4",
		"f987a7253ac413176f2b074cf7815e54",
		"f3392b0822b70005940c7a398e4b70f3",
		"e7159475a2c29b7443b29c7fa6e889d9",
		"d097f3bdfd2022b8845ad8f792aa5825",
		"a9f746462d870fdf8a65dc1f90e061e5",
		"70d869a156d2a1b890bb3df62baf32f7",
		"31be135f97d08fd981231505542fcfa6",
		"9aa508b5b7a84e1c677de54f3e99bc9",
		"5d6af8dedb81196699c329225ee604",
		"2216e584f5fa1ea926041bedfe98",
		"48a170391f7dc42444e8fa2",
	)
)

func mustParseHexInts(values ...string) []*big.Int {
	out := make([]*big.Int, len(values))
	for i, v := range values {
		n, ok := new(big.Int).SetString(v, 16)
		if !ok {
			panic("invalid built-in tick ratio " + v)
		}

		out[i] = n
	}

	return out
}

// SqrtRatioAtTick returns sqrt(1.0001^tick) * 2^96, bit for bit what the
// contract's TickMath.getSqrtRatioAtTick returns.
func SqrtRatioAtTick(tick int32) (*big.Int, error) {
	if tick < MinTick || tick > MaxTick {
		return nil, fmt.Errorf("tick %d is outside of [%d, %d]", tick, MinTick, MaxTick)
	}

	abs := tick
	if abs < 0 {
		abs = -abs
	}

	ratio := new(big.Int).Lsh(big.NewInt(1), 128)
	for i, factor := range tickRatios {
		if abs&(1<<i) != 0 {
			ratio.Mul(ratio, factor)
			ratio.Rsh(ratio, 128)
		}
	}

	if tick > 0 {
		ratio.Div(maxUint256, ratio)
	}

	// Q128 to Q96, rounding up
	remainder := new(big.Int)
	ratio.DivMod(ratio, new(big.Int).Lsh(big.NewInt(1), 32), remainder)

	if remainder.Sign() > 0 {
		ratio.Add(ratio, big.NewInt(1))
	}

	return ratio, nil
}

// TickAtSqrtRatio returns the greatest tick whose sqrt ratio is not above the
// given one, which is what the pool reports as its current tick.
func TickAtSqrtRatio(sqrtPriceX96 *big.Int) (int32, error) {
	lowest, err := SqrtRatioAtTick(MinTick)
	if err != nil {
		return 0, err
	}

	highest, err := SqrtRatioAtTick(MaxTick)
	if err != nil {
		return 0, err
	}

	if sqrtPriceX96 == nil || sqrtPriceX96.Cmp(lowest) < 0 || sqrtPriceX96.Cmp(highest) >= 0 {
		return 0, fmt.Errorf("the sqrt price %s is out of range", sqrtPriceX96)
	}

	// the first tick above the price, less one
	above := sort.Search(int(MaxTick-MinTick), func(i int) bool {
		ratio, err := SqrtRatioAtTick(MinTick + int32(i)) //nolint:gosec // below MaxTick-MinTick
		return err == nil && ratio.Cmp(sqrtPriceX96) > 0
	})

	return MinTick + int32(above) - 1, nil //nolint:gosec // at most MaxTick-MinTick+1
}

// RangeTicks converts a price range into the narrowest pair of usable ticks
// that covers it. The prices are quote per base in human units, and
// baseIsToken0 says how the pool sorted the pair: when it is false the pool's
// price is the reciprocal one, so the two ends swap.
func RangeTicks(
	lowerPrice, upperPrice float64, baseIsToken0 bool, baseDecimals, quoteDecimals int, tickSpacing int32,
) (tickLower, tickUpper int32, err error) {
	if tickSpacing <= 0 {
		return 0, 0, fmt.Errorf("invalid tick spacing %d", tickSpacing)
	}

	if !(lowerPrice > 0) || !(upperPrice > lowerPrice) || math.IsInf(upperPrice, 0) {
		return 0, 0, fmt.Errorf("invalid price range [%v, %v]", lowerPrice, upperPrice)
	}

	scale := math.Pow10(quoteDecimals - baseDecimals)
	low, high := lowerPrice*scale, upperPrice*scale

	if !baseIsToken0 {
		low, high = 1/high, 1/low
	}

	spacing := float64(tickSpacing)
	lower := math.Floor(math.Log(low)/math.Log(1.0001)/spacing) * spacing
	upper := math.Ceil(math.Log(high)/math.Log(1.0001)/spacing) * spacing

	// the outermost usable ticks are the multiples of the spacing
	limit := float64(MaxTick / tickSpacing * tickSpacing)
	lower, upper = math.Max(lower, -limit), math.Min(upper, limit)

	if lower >= upper {
		return 0, 0, fmt.Errorf("the price range [%v, %v] is outside of what a pool can represent", lowerPrice, upperPrice)
	}

	return int32(lower), int32(upper), nil
}
