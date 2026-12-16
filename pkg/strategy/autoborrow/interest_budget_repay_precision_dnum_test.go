//go:build dnum

package autoborrow

import (
	"github.com/c9s/bbgo/pkg/fixedpoint"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
)

func largeFractionalRepaymentTestPrincipal() fixedpoint.Value {
	return Number("99999999.99999991")
}

func largeScientificRepaymentTestPrincipal() fixedpoint.Value {
	return Number("12345678901234560")
}
