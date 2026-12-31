package report

import (
	"image/png"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func curveValues(points []CurvePoint) (values []float64) {
	for _, p := range points {
		values = append(values, p.Value.Float64())
	}
	return values
}

func TestInitialFund_Equity(t *testing.T) {
	fund := &InitialFund{Amount: fixedpoint.NewFromInt(1000), AccumulatedNetProfit: fixedpoint.NewFromInt(50)}
	assert.Equal(t, 1000.0, fund.Equity(fixedpoint.NewFromInt(50)).Float64())
	assert.Equal(t, 980.0, fund.Equity(fixedpoint.NewFromInt(30)).Float64())
}

// the net profit of testProfit is 0.5 less than the profit
func TestEquityCurve_Points(t *testing.T) {
	h := NewPnLHistory(0, ago(3*time.Hour))
	h.Backfill([]types.Profit{*testProfit(ago(5*time.Hour), 10.5), *testProfit(ago(8*time.Hour), 3.5)})
	c := NewEquityCurve(h, fixedpoint.NewFromInt(1000))

	// the equity is 1000 when the history was created, the backfilled profits are part of it
	assert.Equal(t, []float64{990, 1000, 1000}, curveValues(c.Points(EquityCurveModeEquity, ago(6*time.Hour), testNow)))

	h.Add(testProfit(ago(2*time.Hour), -4.5))
	points := c.Points(EquityCurveModeEquity, ago(6*time.Hour), testNow)
	assert.Equal(t, []float64{990, 1000, 995, 995}, curveValues(points))
	assert.Equal(t, ago(6*time.Hour), points[0].Time)
	assert.Equal(t, ago(2*time.Hour), points[2].Time)
	assert.Equal(t, testNow, points[3].Time)

	assert.Equal(t, []float64{0, 10, 5, 5}, curveValues(c.Points(EquityCurveModeRealized, ago(6*time.Hour), testNow)))

	// an earlier end does not include the later profit
	assert.Equal(t, []float64{990, 1000, 1000},
		curveValues(c.Points(EquityCurveModeEquity, ago(6*time.Hour), ago(150*time.Minute))))

	assert.Empty(t, c.Points(EquityCurveModeTotal, ago(6*time.Hour), testNow), "no unrealized sample yet")
	c.AddUnrealized(ago(150*time.Minute), fixedpoint.NewFromInt(7))
	c.AddUnrealized(ago(time.Hour), fixedpoint.NewFromInt(-1))

	points = c.Points(EquityCurveModeTotal, ago(6*time.Hour), testNow)
	assert.Equal(t, []float64{1007, 1002, 994, 994}, curveValues(points))
	assert.Equal(t, ago(150*time.Minute), points[0].Time, "it starts at the first sample")

	// the sample before the range still holds at the start of the range
	points = c.Points(EquityCurveModeTotal, ago(130*time.Minute), testNow)
	assert.Equal(t, []float64{1007, 1002, 994, 994}, curveValues(points))
	assert.Equal(t, ago(130*time.Minute), points[0].Time)
}

func TestEquityCurve_droppedRecords(t *testing.T) {
	h := NewPnLHistory(2, ago(9*time.Hour))
	c := NewEquityCurve(h, fixedpoint.NewFromInt(1000))
	for i := 5; i > 0; i-- {
		h.Add(testProfit(ago(time.Duration(i)*time.Hour), 1.5))
	}

	points := c.Points(EquityCurveModeEquity, ago(9*time.Hour), testNow)
	assert.Equal(t, 1005.0, points[len(points)-1].Value.Float64())
	assert.Equal(t, ago(2*time.Hour), points[0].Time)
	assert.Equal(t, 1003.0, points[0].Value.Float64())
}

func TestEquityCurveMode_Validate(t *testing.T) {
	assert.NoError(t, EquityCurveModeTotal.Validate())
	assert.Error(t, EquityCurveMode("nav").Validate())
}

func TestRenderCurve(t *testing.T) {
	flat := []CurvePoint{
		{Time: ago(time.Hour), Value: fixedpoint.NewFromInt(1000)},
		{Time: testNow, Value: fixedpoint.NewFromInt(1000)},
	}
	buf, err := RenderCurve("flat", "USDT", flat)
	require.NoError(t, err)
	_, err = png.Decode(buf)
	assert.NoError(t, err)

	_, err = RenderCurve("one point", "USDT", flat[:1])
	assert.ErrorIs(t, err, ErrNotEnoughPoints)

	_, err = RenderCurve("no duration", "USDT", []CurvePoint{flat[0], flat[0]})
	assert.ErrorIs(t, err, ErrNotEnoughPoints)
}
