package linregmaker

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/bbgo"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

func TestStrategy_getCanBuySell_MinProfit(t *testing.T) {
	market := types.Market{
		Symbol:        "BTCUSDT",
		BaseCurrency:  "BTC",
		QuoteCurrency: "USDT",
		MinQuantity:   Number(0.01),
		MinNotional:   Number(10),
	}

	// the average cost is 10000, so the min profit prices are 10100 for a long and 9900 for a short
	for _, tc := range []struct {
		name              string
		base, bid, ask    float64
		wantBuy, wantSell bool
	}{
		{"long below the min profit price", 1, 10010, 10020, true, false},
		{"long above the min profit price", 1, 10190, 10200, true, true},
		{"short above the min profit price", -1, 9980, 9990, false, true},
		{"short below the min profit price", -1, 9800, 9810, true, true},
		{"short of the min quantity above the min profit price", -0.01, 9980, 9990, false, true},
		{"dust short above the min profit price", -0.009, 9980, 9990, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			position := types.NewPositionFromMarket(market)
			position.Base = Number(tc.base)
			position.AverageCost = Number(10000)

			account := types.NewAccount()
			account.UpdateBalances(types.BalanceMap{
				market.BaseCurrency:  Balance(market.BaseCurrency, Number(10)),
				market.QuoteCurrency: Balance(market.QuoteCurrency, Number(1000000)),
			})

			s := &Strategy{
				Symbol:              market.Symbol,
				Market:              market,
				Position:            position,
				MaxExposurePosition: Number(10),
				MinProfitSpread:     Number(0.01),
				session:             &bbgo.ExchangeSession{Account: account},
			}

			mid := Number((tc.bid + tc.ask) / 2)
			canBuy, canSell := s.getCanBuySell(Number(0.1), Number(tc.bid), Number(0.1), Number(tc.ask), mid)
			assert.Equal(t, tc.wantBuy, canBuy, "canBuy")
			assert.Equal(t, tc.wantSell, canSell, "canSell")
		})
	}
}
