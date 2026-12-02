package autoborrow

import (
	"context"
	"errors"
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
	note     *AssetActivityNote
	comments []string
}

// recordActivityNotes makes s record the activity notes it posts instead of posting them
func recordActivityNotes(t *testing.T, s *Strategy) *[]postedNote {
	var posted []postedNote
	s.postLiveNote = func(obj livenote.Object, opts ...livenote.Option) {
		note, ok := obj.(*AssetActivityNote)
		require.True(t, ok, "unexpected live note %T", obj)

		p := postedNote{note: note}
		for _, opt := range opts {
			if c, ok := opt.(*livenote.OptionComment); ok {
				p.comments = append(p.comments, c.Text)
			}
		}
		posted = append(posted, p)
	}
	return &posted
}

func TestActivityNote_BorrowAndDeltaShareTheThreadOfTheAssetAndDay(t *testing.T) {
	service := newFakeMarginBorrowRepayService(map[string]fixedpoint.Value{"XYZ": Number(10000), "ABC": Number(10000)})
	account := newTestAccount(Number(10), Balance("USDT", Number(100)), debtBalance("XYZ", Number(20), Number(5)))
	s := newTestStrategy(t, account, service,
		MarginAssetConfig{Asset: "XYZ", Low: Number(100)},
		MarginAssetConfig{Asset: "ABC", Low: Number(50)})
	s.ExchangeSession.Name = "binance"
	posted := recordActivityNotes(t, s)

	s.checkAndBorrow(context.Background())
	s.handleBinanceBalanceUpdateEvent(&binance.BalanceUpdateEvent{
		Asset: "XYZ", Delta: Number(80), ClearTime: types.MillisecondTimestamp(time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)),
	})

	require.Len(t, *posted, 3)
	first, second, delta := (*posted)[0], (*posted)[1], (*posted)[2]

	today := time.Now().UTC().Format(time.DateOnly)
	assert.Equal(t, "autoborrow-activity-binance-XYZ-"+today, first.note.ObjectID())
	assert.Equal(t, first.note.ObjectID(), delta.note.ObjectID(), "the delta goes to the thread of the borrow")
	assert.NotEqual(t, first.note.ObjectID(), second.note.ObjectID(), "each asset has its own note")

	assert.Equal(t, Number(20), first.note.Balance.Available)
	assert.Equal(t, Number(5), first.note.Balance.Borrowed)
	assert.Equal(t, []string{"✅ Borrow 80 XYZ. margin level 10 (min 1.5)"}, first.comments)
	assert.Equal(t, []string{"Balance delta +80 XYZ, cleared at 2024-01-02 03:04:05 UTC"}, delta.comments)
}

func TestActivityNote_FailedBorrow(t *testing.T) {
	service := newFakeMarginBorrowRepayService(map[string]fixedpoint.Value{"XYZ": Number(30)})
	service.borrowErr = errors.New("insufficient collateral")
	account := newTestAccount(Number(10), Balance("USDT", Number(100)))
	s := newTestStrategy(t, account, service, MarginAssetConfig{Asset: "XYZ", Low: Number(100)})
	posted := recordActivityNotes(t, s)

	s.checkAndBorrow(context.Background())

	require.Len(t, *posted, 1)
	assert.Equal(t,
		[]string{"❌ Borrow 30 XYZ failed: insufficient collateral. wanted 100, more than the max borrowable, margin level 10 (min 1.5)"},
		(*posted)[0].comments)
}
