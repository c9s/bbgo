package autoborrow

import (
	"fmt"
	"sort"
	"sync"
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
// session on one UTC day. The borrows, repays and balance deltas of the asset
// that day are posted in its thread, and the note shows the balance of the
// asset as of its last update.
type AssetActivityNote struct {
	AccountLabel string
	SessionName  string
	Exchange     types.ExchangeName
	Asset        string

	// Date is the start of the UTC day the note covers
	Date time.Time

	// Balance is the balance of the asset in the account the session held at UpdatedAt
	Balance     types.Balance
	MarginLevel fixedpoint.Value
	UpdatedAt   time.Time
}

func (n *AssetActivityNote) ObjectID() string {
	return fmt.Sprintf("autoborrow-activity-%s-%s-%s", n.SessionName, n.Asset, n.Date.Format(time.DateOnly))
}

func (n *AssetActivityNote) update(account *types.Account, now time.Time) {
	n.Balance, _ = account.Balance(n.Asset)
	n.MarginLevel = account.MarginLevel
	n.UpdatedAt = now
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

// assetActivity holds today's activity note of each asset. The borrow loop and
// the user data stream both post to it.
type assetActivity struct {
	mu    sync.Mutex
	notes map[string]*AssetActivityNote

	// stale holds the assets whose note was commented on without a balance update
	stale map[string]struct{}
}

func utcDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// activityNoteLocked returns today's note of asset, a new one on the first activity of the day.
// The caller holds s.activity.mu.
func (s *Strategy) activityNoteLocked(asset string, now time.Time) *AssetActivityNote {
	if s.activity.notes == nil {
		s.activity.notes = make(map[string]*AssetActivityNote)
		s.activity.stale = make(map[string]struct{})
	}

	date := utcDay(now)
	if note, ok := s.activity.notes[asset]; ok && note.Date.Equal(date) {
		return note
	}

	note := &AssetActivityNote{
		AccountLabel: s.ExchangeSession.GetAccountLabel(),
		SessionName:  s.ExchangeSession.Name,
		Exchange:     s.ExchangeSession.ExchangeName,
		Asset:        asset,
		Date:         date,
	}
	note.update(s.ExchangeSession.GetAccount(), now)
	s.activity.notes[asset] = note
	return note
}

func (s *Strategy) postActivityNote(note *AssetActivityNote, opts ...livenote.Option) {
	post := s.postLiveNote
	if post == nil {
		post = bbgo.PostLiveNote
	}
	post(note, opts...)
}

// commentAssetActivity posts obj in the thread of today's note of asset. With
// an account the note shows the balance in it; without one the note keeps the
// balance it shows until refreshAssetActivity.
func (s *Strategy) commentAssetActivity(asset string, obj any, account *types.Account) {
	s.activity.mu.Lock()
	defer s.activity.mu.Unlock()

	now := time.Now()
	note := s.activityNoteLocked(asset, now)
	if account != nil {
		note.update(account, now)
		delete(s.activity.stale, asset)
	} else {
		s.activity.stale[asset] = struct{}{}
	}

	s.postActivityNote(note, livenote.CommentObject(obj))
}

// refreshAssetActivity updates the balance of every note commented on without
// one, from the account the session holds: it queries nothing. The borrow loop
// calls it once at its end, after its repays and borrows.
func (s *Strategy) refreshAssetActivity() {
	s.activity.mu.Lock()
	defer s.activity.mu.Unlock()

	if len(s.activity.stale) == 0 {
		return
	}

	assets := make([]string, 0, len(s.activity.stale))
	for asset := range s.activity.stale {
		assets = append(assets, asset)
	}
	sort.Strings(assets)

	now := time.Now()
	account := s.ExchangeSession.GetAccount()
	for _, asset := range assets {
		delete(s.activity.stale, asset)

		// a note of a past day keeps its last state
		note := s.activity.notes[asset]
		if !note.Date.Equal(utcDay(now)) {
			continue
		}

		note.update(account, now)
		s.postActivityNote(note)
	}
}
