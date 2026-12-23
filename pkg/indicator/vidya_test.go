package indicator

import (
	"math"
	"testing"

	"github.com/c9s/bbgo/pkg/types"
	"github.com/stretchr/testify/assert"
)

func Test_VIDYA(t *testing.T) {
	vidya := &VIDYA{IntervalWindow: types.IntervalWindow{Window: 16}}
	vidya.Update(1)
	assert.Equal(t, vidya.Last(0), 1.)
	vidya.Update(2)
	newV := 2./17.*2. + 1.*(1.-2./17.)
	assert.Equal(t, vidya.Last(0), newV)
	vidya.Update(1)
	assert.Equal(t, vidya.Last(0), vidya.Index(1))
}

func TestVidyaZeroChandeMomentumStaysFinite(t *testing.T) {
	vidya := &VIDYA{IntervalWindow: types.IntervalWindow{Window: 3}}
	vidya.Update(100)
	for i := 0; i < 10; i++ {
		vidya.Update(100)
		v := vidya.Last(0)
		assert.False(t, math.IsNaN(v) || math.IsInf(v, 0), "VIDYA[%d]=%v", i, v)
	}
}
