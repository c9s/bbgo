//go:build !dnum

package autoborrow

import "github.com/c9s/bbgo/pkg/fixedpoint"

func largeFractionalRepaymentTestPrincipal() fixedpoint.Value {
	return fixedpoint.Value(9_999_999_999_999_991)
}

func largeScientificRepaymentTestPrincipal() fixedpoint.Value {
	return fixedpoint.Value(9_000_000_000_000_000_000)
}
