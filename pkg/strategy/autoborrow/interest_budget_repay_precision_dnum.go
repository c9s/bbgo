//go:build dnum

package autoborrow

import (
	"math/big"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

func fixedpointRepaymentValueFromUnits(_ *big.Int, decimal string) (fixedpoint.Value, error) {
	return fixedpoint.NewFromString(decimal)
}
