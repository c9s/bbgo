package report

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/wcharczuk/go-chart/v2"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// EquityCurveMode selects what the curve is made of
type EquityCurveMode string

const (
	// EquityCurveModeRealized is the cumulative realized net profit, starting from zero
	EquityCurveModeRealized EquityCurveMode = "realized"

	// EquityCurveModeEquity is initial fund + realized net profit
	EquityCurveModeEquity EquityCurveMode = "equity"

	// EquityCurveModeTotal is initial fund + realized net profit + unrealized profit
	EquityCurveModeTotal EquityCurveMode = "total"
)

func (m EquityCurveMode) Validate() error {
	switch m {
	case EquityCurveModeRealized, EquityCurveModeEquity, EquityCurveModeTotal:
		return nil
	}
	return fmt.Errorf("invalid equity curve mode %q, valid modes: realized, equity, total", string(m))
}

// InitialFund is the fund a strategy started with. It is captured once and persisted.
type InitialFund struct {
	Currency string           `json:"currency"`
	Amount   fixedpoint.Value `json:"amount"`
	Time     time.Time        `json:"time"`

	// AccumulatedNetProfit is ProfitStats.AccumulatedNetProfit when the fund was
	// captured, the profit made before that is already part of Amount.
	AccumulatedNetProfit fixedpoint.Value `json:"accumulatedNetProfit"`
}

// Equity returns the fund plus the net profit realized since it was captured
func (f *InitialFund) Equity(accumulatedNetProfit fixedpoint.Value) fixedpoint.Value {
	return f.Amount.Add(accumulatedNetProfit).Sub(f.AccumulatedNetProfit)
}

// CurvePoint is the value of a curve from Time until the next point
type CurvePoint struct {
	Time  time.Time        `json:"time"`
	Value fixedpoint.Value `json:"value"`
}

// EquityCurve builds the curves from the realized profits of a PnLHistory and
// the samples of the unrealized profit.
type EquityCurve struct {
	history *PnLHistory

	// startEquity is the equity when the history was created
	startEquity fixedpoint.Value

	mu         sync.Mutex
	unrealized []CurvePoint
}

// NewEquityCurve creates the curves. startEquity is the equity at the time the
// history was created, before any profit was added to it. The backfilled profits
// are older than that, so they shape the past but do not change it.
func NewEquityCurve(history *PnLHistory, startEquity fixedpoint.Value) *EquityCurve {
	return &EquityCurve{history: history, startEquity: startEquity}
}

// AddUnrealized adds a sample of the unrealized profit. The samples must be
// added in time order. They are only kept in memory.
func (c *EquityCurve) AddUnrealized(t time.Time, profit fixedpoint.Value) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.unrealized = append(c.unrealized, CurvePoint{Time: t, Value: profit})
	if n := len(c.unrealized) - c.history.Limit(); n > 0 {
		c.unrealized = c.unrealized[n:]
	}
}

// Points returns the curve in [from, to). It starts later than from when there
// is no earlier data: the total curve starts at the first unrealized sample.
func (c *EquityCurve) Points(mode EquityCurveMode, from, to time.Time) []CurvePoint {
	points := c.history.cumulative(c.startEquity, from, to)
	if len(points) == 0 {
		return nil
	}

	switch mode {
	case EquityCurveModeRealized:
		base := points[0].Value
		for i := range points {
			points[i].Value = points[i].Value.Sub(base)
		}
	case EquityCurveModeTotal:
		return c.addUnrealized(points)
	}
	return points
}

// addUnrealized merges the realized points with the unrealized samples by time
func (c *EquityCurve) addUnrealized(realized []CurvePoint) []CurvePoint {
	c.mu.Lock()
	defer c.mu.Unlock()

	var points []CurvePoint
	from, to := realized[0].Time, realized[len(realized)-1].Time

	var r, u fixedpoint.Value
	i, j := 0, 0
	for i < len(realized) || j < len(c.unrealized) {
		var t time.Time
		if j >= len(c.unrealized) || (i < len(realized) && realized[i].Time.Before(c.unrealized[j].Time)) {
			t, r = realized[i].Time, realized[i].Value
			i++
		} else {
			t, u = c.unrealized[j].Time, c.unrealized[j].Value
			j++
		}

		if j > 0 && !t.Before(from) && !t.After(to) && i > 0 {
			points = append(points, CurvePoint{Time: t, Value: r.Add(u)})
		}
	}
	return points
}

// ErrNotEnoughPoints is returned when there is nothing to draw yet
var ErrNotEnoughPoints = errors.New("not enough points to draw the curve")

// RenderCurve draws the points as a PNG image
func RenderCurve(title, unit string, points []CurvePoint) (*bytes.Buffer, error) {
	if len(points) < 2 || !points[0].Time.Before(points[len(points)-1].Time) {
		return nil, ErrNotEnoughPoints
	}

	var x []time.Time
	var y []float64
	minY, maxY := points[0].Value.Float64(), points[0].Value.Float64()
	for i, p := range points {
		v := p.Value.Float64()
		if i > 0 {
			// the value holds until the next point, so draw steps and not slopes
			x = append(x, p.Time)
			y = append(y, y[len(y)-1])
		}
		x = append(x, p.Time)
		y = append(y, v)
		minY, maxY = min(minY, v), max(maxY, v)
	}

	// go-chart refuses to draw a flat line without an explicit range
	padding := (maxY - minY) * 0.05
	if padding == 0 {
		padding = 1
	}

	timeFormat := "01-02 15:04"
	if points[len(points)-1].Time.Sub(points[0].Time) <= 24*time.Hour {
		timeFormat = "15:04"
	}

	graph := chart.Chart{
		Title:      title,
		Width:      1200,
		Height:     500,
		Background: chart.Style{Padding: chart.Box{Top: 50, Left: 20, Right: 20, Bottom: 20}},
		XAxis:      chart.XAxis{ValueFormatter: chart.TimeValueFormatterWithFormat(timeFormat)},
		YAxis: chart.YAxis{
			Name:  unit,
			Range: &chart.ContinuousRange{Min: minY - padding, Max: maxY + padding},
		},
		// it is not used, but go-chart draws it anyway
		YAxisSecondary: chart.HideYAxis(),
		Series:         []chart.Series{chart.TimeSeries{XValues: x, YValues: y}},
	}

	var buf bytes.Buffer
	if err := graph.Render(chart.PNG, &buf); err != nil {
		return nil, err
	}
	return &buf, nil
}
