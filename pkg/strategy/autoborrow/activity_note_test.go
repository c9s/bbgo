package autoborrow

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/binance"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/livenote"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

type postedNote struct {
	id       string
	balance  fixedpoint.Value
	comments []any
}

// recordActivityNotes makes s record the activity notes it posts instead of posting them
func recordActivityNotes(t *testing.T, s *Strategy) *[]postedNote {
	var posted []postedNote
	s.postLiveNote = func(obj livenote.Object, opts ...livenote.Option) {
		note, ok := obj.(*AssetActivityNote)
		require.True(t, ok, "unexpected live note %T", obj)

		p := postedNote{id: note.ObjectID(), balance: note.Balance.Available}
		for _, opt := range opts {
			if c, ok := opt.(*livenote.OptionCommentObject); ok {
				p.comments = append(p.comments, c.Object)
			}
		}
		posted = append(posted, p)
	}
	return &posted
}

func TestActivityNote_ThreadPerAssetAndDay(t *testing.T) {
	service := newFakeMarginBorrowRepayService(map[string]fixedpoint.Value{"XYZ": Number(10000), "ABC": Number(10000)})
	account := newTestAccount(Number(10), Balance("USDT", Number(100)), Balance("XYZ", Number(20)))
	s := newTestStrategy(t, account, service,
		MarginAssetConfig{Asset: "XYZ", Low: Number(100)},
		MarginAssetConfig{Asset: "ABC", Low: Number(50)})
	s.ExchangeSession.Name = "binance"
	posted := recordActivityNotes(t, s)

	s.checkAndBorrow(context.Background())

	today := time.Now().UTC().Format(time.DateOnly)
	xyz, abc := "autoborrow-activity-binance-XYZ-"+today, "autoborrow-activity-binance-ABC-"+today

	require.Len(t, *posted, 4)
	borrowXYZ, borrowABC := (*posted)[0], (*posted)[1]
	assert.Equal(t, xyz, borrowXYZ.id)
	assert.Equal(t, abc, borrowABC.id)

	// the borrows keep their notification, in the thread of the asset
	require.Len(t, borrowXYZ.comments, 1)
	action, ok := borrowXYZ.comments[0].(*MarginAction)
	require.True(t, ok)
	assert.Equal(t, "Borrow", action.Action)
	assert.Equal(t, Number(80), action.Amount)

	// then each note is updated once, when the run is done
	assert.Equal(t, []string{abc, xyz}, []string{(*posted)[2].id, (*posted)[3].id})
	assert.Empty(t, (*posted)[2].comments)
	assert.Empty(t, (*posted)[3].comments)

	// a balance delta of the stream goes to the same thread, with the balance the session holds
	account.UpdateBalances(map[string]types.Balance{"XYZ": Balance("XYZ", Number(100))})
	event := &binance.BalanceUpdateEvent{Asset: "XYZ", Delta: Number(80)}
	s.handleBinanceBalanceUpdateEvent(event)

	delta := (*posted)[len(*posted)-1]
	assert.Equal(t, xyz, delta.id)
	assert.Equal(t, []any{event}, delta.comments)
	assert.Equal(t, Number(100), delta.balance)
}
