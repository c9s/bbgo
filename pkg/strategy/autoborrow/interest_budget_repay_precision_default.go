//go:build !dnum

package autoborrow

import (
	"fmt"
	"math/big"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

func fixedpointRepaymentValueFromUnits(units *big.Int, _ string) (fixedpoint.Value, error) {
	if !units.IsInt64() {
		return fixedpoint.Zero, fmt.Errorf("repayment principal %s exceeds fixedpoint range", units)
	}
	return fixedpoint.Value(units.Int64()), nil
}
