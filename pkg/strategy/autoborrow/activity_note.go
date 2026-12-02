package autoborrow

import (
	"fmt"
	"time"

	"github.com/slack-go/slack"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/livenote"
	"github.com/c9s/bbgo/pkg/types"
)

// activityNoteTimeLayout formats the times of the activity note, in UTC like its date
const activityNoteTimeLayout = "2006-01-02 15:04:05 UTC"

// AssetActivityNote is the live note of the margin activity of one asset of a
// session on one UTC day. It is posted on the first borrow, repay or balance
// delta of the asset that day, and edited in place on each one after: it
// shows the balance of the asset as of its last update. Each borrow, repay
// and balance delta is a comment in its thread.
type AssetActivityNote struct {
	AccountLabel string
	SessionName  string
	Exchange     types.ExchangeName
	Asset        string

	// Date is the start of the UTC day the note covers
	Date time.Time

	// Balance is the balance of the asset the strategy knew at UpdatedAt
	Balance     types.Balance
	MarginLevel fixedpoint.Value
	UpdatedAt   time.Time
}

func (n *AssetActivityNote) ObjectID() string {
	return fmt.Sprintf("autoborrow-activity-%s-%s-%s", n.SessionName, n.Asset, n.Date.Format(time.DateOnly))
}

func (n *AssetActivityNote) SlackAttachment() slack.Attachment {
	b := n.Balance

	var fields []slack.AttachmentField
	if len(n.AccountLabel) > 0 {
		fields = append(fields, slack.AttachmentField{Title: "Account", Value: n.AccountLabel})
	}

	fields = append(fields,
		slack.AttachmentField{Title: "Available", Value: b.Available.String(), Short: true},
		slack.AttachmentField{Title: "Locked", Value: b.Locked.String(), Short: true},
		slack.AttachmentField{Title: "Borrowed", Value: b.Borrowed.String(), Short: true},
		slack.AttachmentField{Title: "Interest", Value: b.Interest.String(), Short: true},
		slack.AttachmentField{Title: "Net", Value: b.Net().String(), Short: true},
		slack.AttachmentField{Title: "Margin Level", Value: n.MarginLevel.String(), Short: true},
	)

	return slack.Attachment{
		Title:      fmt.Sprintf("%s margin activity %s: %s session", n.Asset, n.Date.Format(time.DateOnly), n.SessionName),
		Text:       "Updated at " + n.UpdatedAt.UTC().Format(activityNoteTimeLayout),
		Fields:     fields,
		Footer:     fmt.Sprintf("%s - balance as of the last update, activity in thread", n.Exchange),
		FooterIcon: types.ExchangeFooterIcon(n.Exchange),
	}
}

// postAssetActivity updates today's activity note of asset with its balance
// in account, and adds comment to the thread of the note
func (s *Strategy) postAssetActivity(account *types.Account, asset, comment string) {
	now := time.Now().UTC()
	balance, _ := account.Balance(asset)

	note := &AssetActivityNote{
		AccountLabel: s.ExchangeSession.GetAccountLabel(),
		SessionName:  s.ExchangeSession.Name,
		Exchange:     s.ExchangeSession.ExchangeName,
		Asset:        asset,
		Date:         time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC),
		Balance:      balance,
		MarginLevel:  account.MarginLevel,
		UpdatedAt:    now,
	}

	post := s.postLiveNote
	if post == nil {
		post = bbgo.PostLiveNote
	}

	post(note, livenote.Comment(comment))
}

// marginActionComment describes a borrow or a repay for the thread of the activity note.
// reason is optional and says why the action was taken.
func marginActionComment(action string, amount fixedpoint.Value, asset, reason string, marginLevel, minMarginLevel fixedpoint.Value, err error) string {
	details := fmt.Sprintf("margin level %s (min %s)", marginLevel.String(), minMarginLevel.String())
	if reason != "" {
		details = reason + ", " + details
	}

	if err != nil {
		return fmt.Sprintf("❌ %s %s %s failed: %v. %s", action, amount.String(), asset, err, details)
	}

	return fmt.Sprintf("✅ %s %s %s. %s", action, amount.String(), asset, details)
}

// balanceDeltaComment describes a balance delta for the thread of the activity note
func balanceDeltaComment(asset string, delta fixedpoint.Value, clearTime time.Time) string {
	sign := ""
	if delta.Sign() > 0 {
		sign = "+"
	}

	return fmt.Sprintf("Balance delta %s%s %s, cleared at %s", sign, delta.String(), asset, clearTime.UTC().Format(activityNoteTimeLayout))
}
