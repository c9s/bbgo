package bfxfunding

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestStrategy_appendTrades(t *testing.T) {
	s := &Strategy{}
	s.appendTrades([]FundingTrade{
		{ID: 1, Time: testNow, Amount: 10},
		{ID: 2, Time: testNow.Add(time.Second), Amount: -20},
	})

	// the page starts with the trades at the time of the last one
	s.appendTrades([]FundingTrade{
		{ID: 2, Time: testNow.Add(time.Second), Amount: -20},
		{ID: 3, Time: testNow.Add(time.Second), Amount: -30},
		{ID: 4, Time: testNow.Add(2 * time.Second), Amount: 40},
	})

	assert.Equal(t, []FundingTrade{
		{ID: 1, Time: testNow, Amount: 10},
		{ID: 2, Time: testNow.Add(time.Second), Amount: 20},
		{ID: 3, Time: testNow.Add(time.Second), Amount: 30},
		{ID: 4, Time: testNow.Add(2 * time.Second), Amount: 40},
	}, s.trades)
}
