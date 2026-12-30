package report

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/types"
)

func TestPnLReport(t *testing.T) {
	stats := types.NewProfitStats(types.Market{Symbol: testSymbol, BaseCurrency: "BTC", QuoteCurrency: "USDT"})
	windows := []types.Duration{
		types.Duration(time.Hour), types.Duration(3 * time.Hour), types.Duration(7 * 24 * time.Hour),
	}

	h := NewPnLHistory(0, time.Time{})
	h.Add(testProfit(ago(2*time.Hour), 10))
	h.Add(testProfit(ago(48*time.Hour), -30))

	base := stats.SlackAttachment()
	attachment := NewPnLReport(stats, h, windows, testNow).SlackAttachment()
	assert.Equal(t, base.Title, attachment.Title)
	assert.Empty(t, attachment.Footer)

	fields := attachment.Fields[len(base.Fields):]
	require.Len(t, fields, 3)
	assert.Equal(t, "Last 1h", fields[0].Title)
	assert.Equal(t, "-", fields[0].Value)
	assert.Equal(t, "Last 3h", fields[1].Title)
	assert.Equal(t, "+10 USDT (net +9.5, 1 trades)", fields[1].Value)
	assert.Equal(t, "Last 7d", fields[2].Title)
	assert.Equal(t, "-20 USDT (net -21, 2 trades)", fields[2].Value)

	text := NewPnLReport(stats, h, windows, testNow).PlainText()
	assert.Contains(t, text, stats.PlainText())
	assert.Contains(t, text, "\nLast 3h: +10 USDT (net +9.5, 1 trades)")
}

func TestPnLReport_incompleteHistory(t *testing.T) {
	stats := types.NewProfitStats(types.Market{Symbol: testSymbol, QuoteCurrency: "USDT"})
	h := NewPnLHistory(0, ago(2*time.Hour))

	r := NewPnLReport(stats, h, []types.Duration{types.Duration(time.Hour)}, testNow)
	assert.Empty(t, r.SlackAttachment().Footer, "the window is fully covered")

	r = NewPnLReport(stats, h, []types.Duration{types.Duration(3 * time.Hour)}, testNow)
	assert.Contains(t, r.SlackAttachment().Footer, "PnL history starts at")
	assert.Contains(t, r.PlainText(), "PnL history starts at")
}

func Test_formatWindow(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Minute:   "30m",
		90 * time.Minute:   "1h30m",
		10 * time.Hour:     "10h",
		24 * time.Hour:     "24h",
		7 * 24 * time.Hour: "7d",
		45 * time.Second:   "45s",
	} {
		assert.Equal(t, want, formatWindow(d))
	}
}
