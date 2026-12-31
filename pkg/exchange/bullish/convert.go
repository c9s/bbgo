package bullish

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/bullish/bullishapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// SupportedIntervals are the candle time buckets of Bullish, in seconds.
var SupportedIntervals = map[types.Interval]int{
	types.Interval1m:  60,
	types.Interval5m:  5 * 60,
	types.Interval30m: 30 * 60,
	types.Interval1h:  60 * 60,
	types.Interval6h:  6 * 60 * 60,
	types.Interval12h: 12 * 60 * 60,
	types.Interval1d:  24 * 60 * 60,
}

var timeBuckets = map[types.Interval]bullishapi.TimeBucket{
	types.Interval1m:  bullishapi.TimeBucket1m,
	types.Interval5m:  bullishapi.TimeBucket5m,
	types.Interval30m: bullishapi.TimeBucket30m,
	types.Interval1h:  bullishapi.TimeBucket1h,
	types.Interval6h:  bullishapi.TimeBucket6h,
	types.Interval12h: bullishapi.TimeBucket12h,
	types.Interval1d:  bullishapi.TimeBucket1d,
}

func toLocalTimeBucket(interval types.Interval) (bullishapi.TimeBucket, error) {
	bucket, ok := timeBuckets[interval]
	if !ok {
		return "", fmt.Errorf("bullish: unsupported interval %s", interval)
	}

	return bucket, nil
}

// isTradableSpotMarket reports whether the market is a spot market orders can be placed on.
func isTradableSpotMarket(m bullishapi.Market) bool {
	return m.MarketType == bullishapi.MarketTypeSpot && m.MarketEnabled && m.SpotTradingEnabled
}

func toGlobalMarket(m bullishapi.Market) types.Market {
	volumePrecision := m.QuantityPrecision.Int()
	return types.Market{
		Exchange:        types.ExchangeBullish,
		Symbol:          m.Symbol,
		LocalSymbol:     m.Symbol,
		PricePrecision:  m.PricePrecision.Int(),
		VolumePrecision: volumePrecision,
		QuotePrecision:  m.QuotePrecision.Int(),
		BaseCurrency:    m.BaseSymbol,
		QuoteCurrency:   m.QuoteSymbol,
		MinQuantity:     m.MinQuantityLimit,
		MaxQuantity:     m.MaxQuantityLimit,
		StepSize:        precisionStep(volumePrecision),
		TickSize:        m.TickSize,
	}
}

// precisionStep returns the smallest increment of a value with the given number of decimals,
// 10^-precision.
func precisionStep(precision int) fixedpoint.Value {
	if precision <= 0 {
		return fixedpoint.One
	}

	return fixedpoint.MustNewFromString("0." + strings.Repeat("0", precision-1) + "1")
}

func toGlobalTicker(t bullishapi.Tick) types.Ticker {
	return types.Ticker{
		Time:   t.CreatedAtTimestamp.Time(),
		Volume: t.BaseVolume,
		Last:   t.Last,
		Open:   t.Open,
		High:   t.High,
		Low:    t.Low,
		Buy:    t.BestBid,
		Sell:   t.BestAsk,
	}
}

// toGlobalKLine converts a candle. Bullish has no quote volume or trade count.
func toGlobalKLine(symbol string, interval types.Interval, c bullishapi.Candle, now time.Time) types.KLine {
	start := c.CreatedAtTimestamp.Time()
	end := start.Add(interval.Duration() - time.Millisecond)
	return types.KLine{
		Exchange:  types.ExchangeBullish,
		Symbol:    symbol,
		StartTime: types.Time(start),
		EndTime:   types.Time(end),
		Interval:  interval,
		Open:      c.Open,
		Close:     c.Close,
		High:      c.High,
		Low:       c.Low,
		Volume:    c.Volume,
		Closed:    !end.After(now),
	}
}

func toGlobalPriceLevels(levels []bullishapi.PriceLevel) types.PriceVolumeSlice {
	out := make(types.PriceVolumeSlice, 0, len(levels))
	for _, l := range levels {
		out = append(out, types.PriceVolume{Price: l.Price, Volume: l.PriceLevelQuantity})
	}

	return out
}

func toGlobalSide(side bullishapi.Side) types.SideType {
	if side == bullishapi.SideSell {
		return types.SideTypeSell
	}

	return types.SideTypeBuy
}

func toLocalSide(side types.SideType) (bullishapi.Side, error) {
	switch side {
	case types.SideTypeBuy:
		return bullishapi.SideBuy, nil
	case types.SideTypeSell:
		return bullishapi.SideSell, nil
	}

	return "", fmt.Errorf("bullish: unsupported side %q", side)
}

// toLocalOrderType returns the order type of a create order command. A maker-only order is an
// order type on Bullish, not a time in force.
func toLocalOrderType(orderType types.OrderType) (bullishapi.OrderType, error) {
	switch orderType {
	case types.OrderTypeLimit:
		return bullishapi.OrderTypeLimit, nil
	case types.OrderTypeLimitMaker:
		return bullishapi.OrderTypePostOnly, nil
	case types.OrderTypeMarket:
		return bullishapi.OrderTypeMarket, nil
	case types.OrderTypeStopLimit:
		return bullishapi.OrderTypeStopLimit, nil
	}

	return "", fmt.Errorf("bullish: unsupported order type %q", orderType)
}

func toGlobalOrderType(t bullishapi.OrderTypeName) types.OrderType {
	switch t {
	case bullishapi.OrderTypeNameMarket:
		return types.OrderTypeMarket
	case bullishapi.OrderTypeNameStopLimit:
		return types.OrderTypeStopLimit
	case bullishapi.OrderTypeNamePostOnly:
		return types.OrderTypeLimitMaker
	}

	return types.OrderTypeLimit
}

func toLocalTimeInForce(tif types.TimeInForce) (bullishapi.TimeInForce, error) {
	switch tif {
	case "", types.TimeInForceGTC:
		return bullishapi.TimeInForceGTC, nil
	case types.TimeInForceIOC:
		return bullishapi.TimeInForceIOC, nil
	case types.TimeInForceFOK:
		return bullishapi.TimeInForceFOK, nil
	}

	return "", fmt.Errorf("bullish: unsupported time in force %q", tif)
}

// toGlobalOrderStatus maps the order status. Bullish has no partially filled status: such an
// order is OPEN with a filled quantity.
//
// CLOSED does not mean filled. The order history (/v2/history/orders) reports a cancelled
// order as CLOSED with statusReason "User cancelled", where /v2/orders says CANCELLED
// (verified), so a CLOSED order short of its quantity is cancelled.
func toGlobalOrderStatus(status bullishapi.OrderStatus, quantity, filled fixedpoint.Value) types.OrderStatus {
	switch status {
	case bullishapi.OrderStatusOpen:
		if filled.Sign() > 0 {
			return types.OrderStatusPartiallyFilled
		}

		return types.OrderStatusNew
	case bullishapi.OrderStatusClosed:
		if quantity.Sign() > 0 && filled.Compare(quantity) < 0 {
			return types.OrderStatusCanceled
		}

		return types.OrderStatusFilled
	case bullishapi.OrderStatusCancelled:
		return types.OrderStatusCanceled
	case bullishapi.OrderStatusRejected:
		return types.OrderStatusRejected
	}

	return types.OrderStatus(status)
}

// parseID parses a Bullish id. Order and trade ids are numeric i64 values sent as strings.
func parseID(s string) uint64 {
	id, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}

	return id
}

func toGlobalOrder(o bullishapi.Order) types.Order {
	created := o.CreatedAtTimestamp.Time()
	return types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: o.ClientOrderID,
			Symbol:        o.Symbol,
			Side:          toGlobalSide(o.Side),
			Type:          toGlobalOrderType(o.Type),
			Price:         o.Price,
			StopPrice:     o.StopPrice,
			Quantity:      o.Quantity,
			AveragePrice:  o.AverageFillPrice,
			TimeInForce:   types.TimeInForce(o.TimeInForce),
		},
		Exchange:         types.ExchangeBullish,
		OrderID:          parseID(o.OrderID),
		UUID:             o.OrderID,
		Status:           toGlobalOrderStatus(o.Status, o.Quantity, o.QuantityFilled),
		OriginalStatus:   string(o.Status),
		ExecutedQuantity: o.QuantityFilled,
		IsWorking:        o.Status == bullishapi.OrderStatusOpen,
		CreationTime:     types.Time(created),
		// Bullish reports no update time; the creation time is the closest there is
		UpdateTime: types.Time(created),
		IsMargin:   o.AllowBorrow,
	}
}

// toGlobalTrade converts a trade. The fee is charged either in the base or in the quote asset,
// whichever of baseFee and quoteFee is not zero, so the market is needed for the currency.
func toGlobalTrade(t bullishapi.Trade, market types.Market) types.Trade {
	fee, feeCurrency := t.QuoteFee, market.QuoteCurrency
	if t.BaseFee.Sign() != 0 {
		fee, feeCurrency = t.BaseFee, market.BaseCurrency
	}

	side := toGlobalSide(t.Side)
	return types.Trade{
		ID:            parseID(t.TradeID),
		OrderID:       parseID(t.OrderID),
		OrderUUID:     t.OrderID,
		Exchange:      types.ExchangeBullish,
		Price:         t.Price,
		Quantity:      t.Quantity,
		QuoteQuantity: t.QuoteAmount,
		Symbol:        t.Symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       !t.IsTaker,
		Time:          types.Time(t.CreatedAtTimestamp.Time()),
		Fee:           fee,
		FeeCurrency:   feeCurrency,
	}
}

func toGlobalBalances(accounts []bullishapi.AssetAccount) types.BalanceMap {
	balances := types.BalanceMap{}
	for _, a := range accounts {
		balances[a.AssetSymbol] = toGlobalBalance(a)
	}

	return balances
}

func toGlobalBalance(a bullishapi.AssetAccount) types.Balance {
	return types.Balance{
		Currency:  a.AssetSymbol,
		Available: a.AvailableQuantity,
		Locked:    a.LockedQuantity,
		Borrowed:  a.BorrowedQuantity,
		NetAsset:  a.AvailableQuantity.Add(a.LockedQuantity).Sub(a.BorrowedQuantity),
	}
}
