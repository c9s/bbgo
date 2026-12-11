package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
)
import "github.com/c9s/bbgo/pkg/fixedpoint"

func Test_trimTrailingZero(t *testing.T) {
	type args struct {
		a string
	}
	tests := []struct {
		name string
		args args
		want string
	}{
		{
			name: "trailing floating zero",
			args: args{
				a: "1.23400000",
			},
			want: "1.234",
		},
		{
			name: "trailing zero of an integer",
			args: args{
				a: "1.00000",
			},
			want: "1",
		},
		{
			name: "non trailing zero",
			args: args{
				a: "1.00012345",
			},
			want: "1.00012345",
		},
		{
			name: "integer",
			args: args{
				a: "1200000",
			},
			want: "1200000",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fixedpoint.MustNewFromString(tt.args.a).String(); got != tt.want {
				t.Errorf("trimTrailingZero() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTrade_Key_IncludesSymbol(t *testing.T) {
	// Binance numbers trades per symbol, so two symbols can share a trade ID
	a := Trade{Exchange: ExchangeBinance, Symbol: "BTCUSDT", ID: 1, Side: SideTypeBuy}
	b := Trade{Exchange: ExchangeBinance, Symbol: "ETHUSDT", ID: 1, Side: SideTypeBuy}
	assert.NotEqual(t, a.Key(), b.Key())
	assert.NotEqual(t, a.Key().String(), b.Key().String())

	// a self-trade carries one ID for both sides
	c := a
	c.Side = SideTypeSell
	assert.NotEqual(t, a.Key(), c.Key())

	assert.Equal(t, "binance-BTCUSDT-1-BUY", a.Key().String())
}
