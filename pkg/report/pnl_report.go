package report

import (
	"fmt"
	"strings"
	"time"

	"github.com/slack-go/slack"

	"github.com/c9s/bbgo/pkg/style"
	"github.com/c9s/bbgo/pkg/types"
)

type pnlWindow struct {
	label   string
	summary PnLSummary
}

// PnLReport is a notification object: the profit stats message, followed by the
// PnL of the recent time windows.
type PnLReport struct {
	stats   *types.ProfitStats
	windows []pnlWindow

	// since is set when the history does not reach back to the start of every window
	since time.Time
}

// NewPnLReport sums the history over each window that ends at now.
func NewPnLReport(
	stats *types.ProfitStats, history *PnLHistory, windows []types.Duration, now time.Time,
) *PnLReport {
	r := &PnLReport{stats: stats}

	since := history.Since()
	for _, w := range windows {
		from := now.Add(-w.Duration())
		if from.Before(since) {
			r.since = since
		}

		r.windows = append(r.windows, pnlWindow{
			label:   "Last " + formatWindow(w.Duration()),
			summary: history.Summary(from, time.Time{}),
		})
	}
	return r
}

func (r *PnLReport) SlackAttachment() slack.Attachment {
	attachment := r.stats.SlackAttachment()
	for _, w := range r.windows {
		attachment.Fields = append(attachment.Fields, slack.AttachmentField{
			Title: w.label,
			Value: r.format(w.summary),
			Short: true,
		})
	}

	if !r.since.IsZero() {
		attachment.Footer = r.sinceNote()
	}
	return attachment
}

func (r *PnLReport) PlainText() string {
	var sb strings.Builder
	sb.WriteString(r.stats.PlainText())
	for _, w := range r.windows {
		sb.WriteString("\n" + w.label + ": " + r.format(w.summary))
	}

	if !r.since.IsZero() {
		sb.WriteString("\n" + r.sinceNote())
	}
	return sb.String()
}

func (r *PnLReport) format(s PnLSummary) string {
	if s.Count == 0 {
		return "-"
	}

	return fmt.Sprintf("%s %s (net %s, %d trades)",
		style.PnLSignString(s.Profit), r.stats.QuoteCurrency,
		style.PnLSignString(s.NetProfit), s.Count)
}

func (r *PnLReport) sinceNote() string {
	return "PnL history starts at " + r.since.Local().Format(time.RFC822)
}

// formatWindow formats 3h as "3h" and 168h as "7d", time.Duration prints "3h0m0s"
func formatWindow(d time.Duration) string {
	const day = 24 * time.Hour
	if d > day && d%day == 0 {
		return fmt.Sprintf("%dd", d/day)
	}

	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
