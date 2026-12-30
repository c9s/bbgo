package v3

import (
	"math/big"
)

// AmountsForLiquidity returns the token amounts that a liquidity between two
// sqrt prices holds at the current sqrt price, rounded down as a withdrawal
// does. Below the range it is all token0, above it is all token1.
func AmountsForLiquidity(sqrtPrice, sqrtLower, sqrtUpper, liquidity *big.Int) (amount0, amount1 *big.Int) {
	current := clamp(sqrtPrice, sqrtLower, sqrtUpper)

	// amount0 = L * (1/current - 1/upper)
	amount0 = new(big.Int).Sub(sqrtUpper, current)
	amount0.Mul(amount0, liquidity)
	amount0.Lsh(amount0, 96)
	amount0.Div(amount0, sqrtUpper)
	amount0.Div(amount0, current)

	// amount1 = L * (current - lower)
	amount1 = new(big.Int).Sub(current, sqrtLower)
	amount1.Mul(amount1, liquidity)
	amount1.Rsh(amount1, 96)

	return amount0, amount1
}

// LiquidityForAmounts returns the largest liquidity that the two amounts can
// fund at the current sqrt price. It is what a mint gives.
func LiquidityForAmounts(sqrtPrice, sqrtLower, sqrtUpper, amount0, amount1 *big.Int) *big.Int {
	current := clamp(sqrtPrice, sqrtLower, sqrtUpper)

	var fromAmount0, fromAmount1 *big.Int

	if width := new(big.Int).Sub(sqrtUpper, current); width.Sign() > 0 {
		fromAmount0 = new(big.Int).Mul(current, sqrtUpper)
		fromAmount0.Rsh(fromAmount0, 96)
		fromAmount0.Mul(fromAmount0, amount0)
		fromAmount0.Div(fromAmount0, width)
	}

	if width := new(big.Int).Sub(current, sqrtLower); width.Sign() > 0 {
		fromAmount1 = new(big.Int).Lsh(amount1, 96)
		fromAmount1.Div(fromAmount1, width)
	}

	switch {
	case fromAmount0 == nil && fromAmount1 == nil:
		return new(big.Int)
	case fromAmount0 == nil:
		return fromAmount1
	case fromAmount1 == nil:
		return fromAmount0
	}

	return minBig(fromAmount0, fromAmount1)
}

// PositionFill is the part of one swap that one position traded, in raw base
// units.
type PositionFill struct {
	// Amount0 and Amount1 are the position's own deltas, without the fee:
	// positive was received by the position, negative was paid out.
	Amount0 *big.Int
	Amount1 *big.Int

	// Fee0 and Fee1 are the fees the position earned, on the side it received.
	// They are derived from the amounts rather than read from the pool, so they
	// can be a few base units off what a collect pays.
	Fee0 *big.Int
	Fee1 *big.Int
}

// Empty reports whether the swap did not trade against the position.
func (f PositionFill) Empty() bool {
	return f.Amount0.Sign() == 0 && f.Amount1.Sign() == 0
}

// FillOf returns the part of a swap that a position traded.
//
// The pool reports only its own totals. But a position is worth exactly
// AmountsForLiquidity at any price, so what it traded is the difference between
// the price before and after the swap, limited to its range. That holds however
// many ticks the swap crossed and whoever else was in the range.
//
// sqrtBefore is the pool price before the swap, which the event does not carry:
// it is the price after the previous one.
func FillOf(event *SwapEvent, sqrtBefore, sqrtLower, sqrtUpper, liquidity *big.Int, fee uint32) PositionFill {
	before0, before1 := AmountsForLiquidity(sqrtBefore, sqrtLower, sqrtUpper, liquidity)
	after0, after1 := AmountsForLiquidity(event.SqrtPriceX96, sqrtLower, sqrtUpper, liquidity)

	fill := PositionFill{
		Amount0: after0.Sub(after0, before0),
		Amount1: after1.Sub(after1, before1),
	}

	fill.Fee0 = positionFee(fill.Amount0, event.Amount0, event.ProtocolFee0, fee)
	fill.Fee1 = positionFee(fill.Amount1, event.Amount1, event.ProtocolFee1, fee)

	return fill
}

// positionFee returns the fee on an amount that a position received, less the
// share the protocol took of the whole swap.
func positionFee(received, poolReceived, protocolFee *big.Int, fee uint32) *big.Int {
	if received.Sign() <= 0 || fee == 0 || fee >= 1e6 {
		return new(big.Int)
	}

	// the fee is charged on the input including the fee
	out := new(big.Int).Mul(received, big.NewInt(int64(fee)))
	out.Div(out, big.NewInt(int64(1e6-fee)))

	if protocolFee == nil || protocolFee.Sign() == 0 {
		return out
	}

	total := new(big.Int).Mul(poolReceived, big.NewInt(int64(fee)))
	total.Div(total, big.NewInt(1e6))

	kept := new(big.Int).Sub(total, protocolFee)
	if total.Sign() <= 0 || kept.Sign() <= 0 {
		return new(big.Int)
	}

	return out.Mul(out, kept).Div(out, total)
}

func clamp(value, lower, upper *big.Int) *big.Int {
	if value.Cmp(lower) < 0 {
		return lower
	}

	if value.Cmp(upper) > 0 {
		return upper
	}

	return value
}

func minBig(a, b *big.Int) *big.Int {
	if a.Cmp(b) < 0 {
		return a
	}

	return b
}
