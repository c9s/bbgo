package indicatorv2

import (
	"github.com/c9s/bbgo/pkg/types"
)

type KDJStream struct {
	*types.Float64Series
	K      *SMAStream
	D      *SMAStream
	min    *MINStream
	max    *MAXStream
	window int
}

// The Kdj function calculates the KDJ  indicator, also known as
// the Random Index. KDJ is calculated similar to the Stochastic
// Oscillator with the difference of having the J line. It is
// used to analyze the trend and entry points.
//
// The K and D lines show if the asset is overbought when they
// crosses above 80%, and oversold when they crosses below
// 20%. The J line represents the divergence.
//
// RSV = ((Closing - Min(Low, rPeriod))
//
//	/ (Max(High, rPeriod) - Min(Low, rPeriod))) * 100
//
// When the lookback high equals the low, RSV is 50 so a flat market does not
// poison K, D, and J with NaN. That matches Stoch on a zero range.
//
// K = Sma(RSV, kPeriod)
// D = Sma(K, dPeriod)
// J = (3 * K) - (2 * D)
func KDJ(source KLineSubscription, window, kWindow, dWindow int) *KDJStream {

	s := &KDJStream{
		Float64Series: types.NewFloat64Series(),
		min:           MIN(LowPrices(source), window),
		max:           MAX(HighPrices(source), window),
		K:             SMA(nil, kWindow),
		D:             SMA(nil, dWindow),
		window:        window,
	}
	source.AddSubscriber(func(v types.KLine) {
		closing := v.Close.Float64()
		highest := s.max.Last(0)
		lowest := s.min.Last(0)
		rsv := 50.0
		if highest != lowest {
			rsv = (closing - lowest) / (highest - lowest) * 100
		}
		k := s.K.Calculate(rsv)
		d := s.D.Calculate(k)
		j := (3 * k) - (2 * d)
		s.PushAndEmit(j)
	})

	return s
}

// The DefaultKdj function calculates KDJ based on default periods
// consisting of window of 9, kPeriod of 3, and dPeriod of 3.
func KDJDefault(source KLineSubscription) *KDJStream {
	return KDJ(source, 9, 3, 3)
}

func (s *KDJStream) Truncate() {
	s.Slice = s.Slice.Truncate(MaxSliceSize)
}
