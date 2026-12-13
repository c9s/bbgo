package kraken

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func TestToGlobalOrderStatus(t *testing.T) {
	zero := fixedpoint.Zero
	some := num("0.1")

	assert.Equal(t, types.OrderStatusNew, toGlobalOrderStatus(krakenapi.OrderStatusPending, zero))
	assert.Equal(t, types.OrderStatusNew, toGlobalOrderStatus(krakenapi.OrderStatusOpen, zero))
	assert.Equal(t, types.OrderStatusPartiallyFilled, toGlobalOrderStatus(krakenapi.OrderStatusOpen, some))
	assert.Equal(t, types.OrderStatusFilled, toGlobalOrderStatus(krakenapi.OrderStatusClosed, some))
	assert.Equal(t, types.OrderStatusCanceled, toGlobalOrderStatus(krakenapi.OrderStatusCanceled, some))
	assert.Equal(t, types.OrderStatusExpired, toGlobalOrderStatus(krakenapi.OrderStatusExpired, zero))
}

func TestToGlobalOrderType(t *testing.T) {
	assert.Equal(t, types.OrderTypeLimit, toGlobalOrderType(krakenapi.OrderTypeLimit, "fciq"))
	assert.Equal(t, types.OrderTypeLimitMaker, toGlobalOrderType(krakenapi.OrderTypeLimit, "fciq,post"))
	assert.Equal(t, types.OrderTypeLimit, toGlobalOrderType(krakenapi.OrderTypeLimit, "postx"))
	assert.Equal(t, types.OrderTypeMarket, toGlobalOrderType(krakenapi.OrderTypeMarket, ""))
	assert.Equal(t, types.OrderTypeStopMarket, toGlobalOrderType(krakenapi.OrderTypeStopLoss, ""))
	assert.Equal(t, types.OrderTypeStopLimit, toGlobalOrderType(krakenapi.OrderTypeStopLossLimit, ""))
}

func TestValidateClientOrderID(t *testing.T) {
	for _, valid := range []string{
		"6d1b345e-2821-40e2-ad83-4ecb18a06876",
		"da8e4ad59b78481c93e589746b0cf91f",
		"arb-20240509-00010",
		"x",
	} {
		assert.NoError(t, validateClientOrderID(valid), valid)
	}

	for _, invalid := range []string{
		"",
		"arb-20240509-000100", // 19 characters
		"has space",
		"6d1b345e-2821-40e2-ad83-4ecb18a0687", // not a UUID, and too long for free text
	} {
		assert.Error(t, validateClientOrderID(invalid), invalid)
	}
}

func TestHistoryRange(t *testing.T) {
	since := time.Now().Add(-72 * time.Hour)
	until := since.Add(time.Hour)

	start, end := historyRange(&since, &until)
	assert.Equal(t, since, start)
	assert.Equal(t, until, end)

	start, end = historyRange(&since, nil)
	assert.Equal(t, since, start)
	assert.Equal(t, since.Add(historyWindow), end, "the range is capped to one window")

	before := time.Now()
	start, end = historyRange(nil, nil)
	assert.False(t, end.Before(before))
	assert.Equal(t, historyWindow, end.Sub(start))
}

func TestPrecisionFromStep(t *testing.T) {
	assert.Equal(t, 1, precisionFromStep(num("0.1")))
	assert.Equal(t, 2, precisionFromStep(num("0.01")))
	assert.Equal(t, 0, precisionFromStep(num("1")))
	assert.Equal(t, 8, precisionFromStep(num("0.00000001")))
	assert.Equal(t, 0, precisionFromStep(fixedpoint.Zero))
}
