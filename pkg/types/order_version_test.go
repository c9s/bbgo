package types

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

func TestOrder_IsNewerThan(t *testing.T) {
	t1 := Time(time.Unix(100, 0))
	t2 := Time(time.Unix(200, 0))

	order := func(status OrderStatus, executed float64, updateTime Time) Order {
		return Order{
			OrderID:          1,
			Status:           status,
			ExecutedQuantity: fixedpoint.NewFromFloat(executed),
			UpdateTime:       updateTime,
		}
	}

	tests := []struct {
		name     string
		o, prev  Order
		expected bool
	}{
		{"new after triggered", order(OrderStatusNew, 0, t2), order(OrderStatusTriggered, 0, t1), true},
		{"partial fill after new", order(OrderStatusPartiallyFilled, 0.1, t2), order(OrderStatusNew, 0, t1), true},
		{"more fill", order(OrderStatusPartiallyFilled, 0.2, t2), order(OrderStatusPartiallyFilled, 0.1, t1), true},
		{"filled after partial", order(OrderStatusFilled, 1, t2), order(OrderStatusPartiallyFilled, 0.1, t1), true},
		{"canceled after partial", order(OrderStatusCanceled, 0.1, t2), order(OrderStatusPartiallyFilled, 0.1, t1), true},
		{"expired after new", order(OrderStatusExpired, 0, t2), order(OrderStatusNew, 0, t1), true},
		{"finished after triggering", order(OrderStatusFinished, 0, t2), order(OrderStatusTriggering, 0, t1), true},
		{"known after unknown", order(OrderStatusNew, 0, t1), order("", 0, t1), true},

		// duplicates are never newer, whatever their update time
		{"same new", order(OrderStatusNew, 0, t1), order(OrderStatusNew, 0, t1), false},
		{"same partial, newer time", order(OrderStatusPartiallyFilled, 0.1, t2), order(OrderStatusPartiallyFilled, 0.1, t1), false},
		{"same filled", order(OrderStatusFilled, 1, t2), order(OrderStatusFilled, 1, t1), false},
		{"same canceled", order(OrderStatusCanceled, 0, t2), order(OrderStatusCanceled, 0, t1), false},

		// a state never goes backwards
		{"new after partial", order(OrderStatusNew, 0, t2), order(OrderStatusPartiallyFilled, 0.1, t1), false},
		{"partial after filled", order(OrderStatusPartiallyFilled, 0.5, t2), order(OrderStatusFilled, 1, t1), false},
		{"less fill", order(OrderStatusPartiallyFilled, 0.1, t2), order(OrderStatusPartiallyFilled, 0.2, t1), false},
		{"unknown after new", order("", 0, t2), order(OrderStatusNew, 0, t1), false},

		// closed states replace each other only when the fill grows
		{"canceled after filled", order(OrderStatusCanceled, 1, t2), order(OrderStatusFilled, 1, t1), false},
		{"filled after canceled, more fill", order(OrderStatusFilled, 1, t2), order(OrderStatusCanceled, 0.4, t1), true},
		{"rejected after canceled", order(OrderStatusRejected, 0, t2), order(OrderStatusCanceled, 0, t1), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.o.IsNewerThan(tt.prev))
		})
	}
}
