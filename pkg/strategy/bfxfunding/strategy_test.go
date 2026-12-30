package bfxfunding

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/service/bfxservice"
	"github.com/c9s/bbgo/pkg/types"
)

func TestStrategy_appendTrades(t *testing.T) {
	s := &Strategy{}
	s.appendTrades([]bfxservice.FundingTrade{
		{ID: 1, Time: types.Time(testNow), Amount: fixedpoint.NewFromFloat(10)},
		{ID: 2, Time: types.Time(testNow.Add(time.Second)), Amount: fixedpoint.NewFromFloat(-20)},
	})

	// the page starts with the trades at the time of the last one
	s.appendTrades([]bfxservice.FundingTrade{
		{ID: 2, Time: types.Time(testNow.Add(time.Second)), Amount: fixedpoint.NewFromFloat(-20)},
		{ID: 3, Time: types.Time(testNow.Add(time.Second)), Amount: fixedpoint.NewFromFloat(-30)},
		{ID: 4, Time: types.Time(testNow.Add(2 * time.Second)), Amount: fixedpoint.NewFromFloat(40)},
	})

	assert.Equal(t, []FundingTrade{
		{ID: 1, Time: testNow, Amount: 10},
		{ID: 2, Time: testNow.Add(time.Second), Amount: 20},
		{ID: 3, Time: testNow.Add(time.Second), Amount: 30},
		{ID: 4, Time: testNow.Add(2 * time.Second), Amount: 40},
	}, s.trades)
}
