package kraken

import (
	"fmt"
	"hash/fnv"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/kraken/krakenapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// SupportedIntervals are the OHLC intervals of Kraken, in seconds. Kraken also has a 15 day
// interval, which bbgo has no type for.
var SupportedIntervals = map[types.Interval]int{
	types.Interval1m:  60,
	types.Interval5m:  5 * 60,
	types.Interval15m: 15 * 60,
	types.Interval30m: 30 * 60,
	types.Interval1h:  60 * 60,
	types.Interval4h:  4 * 60 * 60,
	types.Interval1d:  24 * 60 * 60,
	types.Interval1w:  7 * 24 * 60 * 60,
}

func toLocalInterval(interval types.Interval) (krakenapi.OHLCInterval, error) {
	seconds, ok := SupportedIntervals[interval]
	if !ok {
		return 0, fmt.Errorf("kraken: unsupported interval %s", interval)
	}

	return krakenapi.OHLCInterval(seconds / 60), nil
}

// hashStringID turns a Kraken id (OQCLML-BW3P3-BUCMWZ) into the numeric order id bbgo needs.
// The original id is kept in the UUID field, and is what every request is made with.
func hashStringID(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// precisionFromStep returns the number of decimals of a step size, 0.01 -> 2.
func precisionFromStep(step fixedpoint.Value) int {
	if step.Sign() <= 0 {
		return 0
	}

	return int(math.Round(-math.Log10(step.Float64())))
}

func toGlobalMarket(names pairNames, p krakenapi.AssetPair) types.Market {
	tickSize := p.TickSize
	if tickSize.IsZero() {
		tickSize = fixedpoint.NewFromFloat(math.Pow10(-p.PairDecimals))
	}

	return types.Market{
		Exchange:        types.ExchangeKraken,
		Symbol:          names.Symbol,
		LocalSymbol:     names.Display,
		BaseCurrency:    names.Base,
		QuoteCurrency:   names.Quote,
		PricePrecision:  precisionFromStep(tickSize),
		VolumePrecision: p.LotDecimals,
		QuotePrecision:  p.CostDecimals,
		MinQuantity:     p.OrderMin,
		MinNotional:     p.CostMin,
		StepSize:        fixedpoint.NewFromFloat(math.Pow10(-p.LotDecimals)),
		TickSize:        tickSize,
	}
}

func toGlobalTicker(t krakenapi.Ticker) types.Ticker {
	// the arrays are [<today>, <last 24 hours>]; the rolling 24 hour values are what the
	// other exchanges report
	at := func(vs []fixedpoint.Value, i int) fixedpoint.Value {
		if i < len(vs) {
			return vs[i]
		}

		return fixedpoint.Zero
	}

	return types.Ticker{
		Time:   time.Now(),
		Volume: at(t.Volume, 1),
		Last:   at(t.LastTradeClosed, 0),
		Open:   t.Open,
		High:   at(t.High, 1),
		Low:    at(t.Low, 1),
		Buy:    at(t.Bid, 0),
		Sell:   at(t.Ask, 0),
	}
}

func toGlobalKLine(symbol string, interval types.Interval, o krakenapi.OHLC, closed bool) types.KLine {
	start := o.Time.Time()
	return types.KLine{
		Exchange:       types.ExchangeKraken,
		Symbol:         symbol,
		StartTime:      types.Time(start),
		EndTime:        types.Time(start.Add(interval.Duration() - time.Millisecond)),
		Interval:       interval,
		Open:           o.Open,
		Close:          o.Close,
		High:           o.High,
		Low:            o.Low,
		Volume:         o.Volume,
		QuoteVolume:    o.Volume.Mul(o.VWAP),
		NumberOfTrades: uint64(o.Count),
		Closed:         closed,
	}
}

func toGlobalSide(side krakenapi.Side) types.SideType {
	if side == krakenapi.SideSell {
		return types.SideTypeSell
	}

	return types.SideTypeBuy
}

func toLocalSide(side types.SideType) (krakenapi.Side, error) {
	switch side {
	case types.SideTypeBuy:
		return krakenapi.SideBuy, nil
	case types.SideTypeSell:
		return krakenapi.SideSell, nil
	}

	return "", fmt.Errorf("kraken: unsupported side %q", side)
}

func hasOrderFlag(flags, flag string) bool {
	for _, f := range strings.Split(flags, ",") {
		if strings.TrimSpace(f) == flag {
			return true
		}
	}

	return false
}

func toGlobalOrderType(orderType krakenapi.OrderType, flags string) types.OrderType {
	switch orderType {
	case krakenapi.OrderTypeLimit, krakenapi.OrderTypeIceberg:
		if hasOrderFlag(flags, krakenapi.OrderFlagPost) {
			return types.OrderTypeLimitMaker
		}

		return types.OrderTypeLimit
	case krakenapi.OrderTypeMarket:
		return types.OrderTypeMarket
	case krakenapi.OrderTypeStopLoss:
		return types.OrderTypeStopMarket
	case krakenapi.OrderTypeStopLossLimit:
		return types.OrderTypeStopLimit
	case krakenapi.OrderTypeTakeProfit:
		return types.OrderTypeTakeProfitMarket
	case krakenapi.OrderTypeTakeProfitLimit:
		return types.OrderTypeTakeProfit
	case krakenapi.OrderTypeTrailingStop:
		return types.OrderTypeTrailingStopMarket
	}

	return types.OrderType(strings.ToUpper(string(orderType)))
}

// toGlobalOrderStatus maps the order status. Kraken's "closed" means fully executed; a
// canceled order keeps the canceled status even when it was partially executed, as on the
// other exchanges.
func toGlobalOrderStatus(status krakenapi.OrderStatus, executed fixedpoint.Value) types.OrderStatus {
	switch status {
	case krakenapi.OrderStatusPending:
		return types.OrderStatusNew
	case krakenapi.OrderStatusOpen:
		if executed.Sign() > 0 {
			return types.OrderStatusPartiallyFilled
		}

		return types.OrderStatusNew
	case krakenapi.OrderStatusClosed:
		return types.OrderStatusFilled
	case krakenapi.OrderStatusCanceled:
		return types.OrderStatusCanceled
	case krakenapi.OrderStatusExpired:
		return types.OrderStatusExpired
	}

	return types.OrderStatus(strings.ToUpper(string(status)))
}

func toGlobalOrder(symbol string, o krakenapi.Order) types.Order {
	orderType := toGlobalOrderType(o.Description.OrderType, o.OrderFlags)

	// descr.price is the limit price of limit orders and the trigger price of the stop and
	// take profit orders; descr.price2 is the limit price of the *-limit orders.
	price := o.Description.Price
	var stopPrice fixedpoint.Value
	switch o.Description.OrderType {
	case krakenapi.OrderTypeStopLossLimit, krakenapi.OrderTypeTakeProfitLimit, krakenapi.OrderTypeTrailingStopLimit:
		stopPrice = o.Description.Price
		price = o.Description.Price2
	case krakenapi.OrderTypeStopLoss, krakenapi.OrderTypeTakeProfit, krakenapi.OrderTypeTrailingStop:
		stopPrice = o.Description.Price
		price = fixedpoint.Zero
	case krakenapi.OrderTypeMarket:
		price = fixedpoint.Zero
	}

	updateTime := o.CloseTime.Time()
	if updateTime.IsZero() {
		updateTime = o.OpenTime.Time()
	}

	return types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: o.ClientOrderID,
			Symbol:        symbol,
			Side:          toGlobalSide(o.Description.Side),
			Type:          orderType,
			Price:         price,
			Quantity:      o.Volume,
			AveragePrice:  o.Price,
			StopPrice:     stopPrice,
			TimeInForce:   types.TimeInForce(strings.ToUpper(o.TimeInForce)),
		},
		Exchange:         types.ExchangeKraken,
		OrderID:          hashStringID(o.TxID),
		UUID:             o.TxID,
		Status:           toGlobalOrderStatus(o.Status, o.VolumeExecuted),
		OriginalStatus:   string(o.Status),
		ExecutedQuantity: o.VolumeExecuted,
		IsWorking:        o.Status == krakenapi.OrderStatusOpen || o.Status == krakenapi.OrderStatusPending,
		CreationTime:     types.Time(o.OpenTime.Time()),
		UpdateTime:       types.Time(updateTime),
	}
}

// toGlobalTrade converts an own trade. The fee is documented to be in the quote currency;
// the adapter places every order with the fciq flag, which makes that true for both sides.
func toGlobalTrade(names pairNames, t krakenapi.Trade) types.Trade {
	side := toGlobalSide(t.Side)
	return types.Trade{
		ID:            t.TradeID,
		OrderID:       hashStringID(t.OrderTxID),
		OrderUUID:     t.OrderTxID,
		Exchange:      types.ExchangeKraken,
		Price:         t.Price,
		Quantity:      t.Volume,
		QuoteQuantity: t.Cost,
		Symbol:        names.Symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       t.Maker,
		Time:          types.Time(t.Time.Time()),
		Fee:           t.Fee,
		FeeCurrency:   names.Quote,
	}
}

// toGlobalBalances converts the BalanceEx response. Only the spot balances are kept; the keys
// with a wallet suffix (XXBT.F, DOT.S, ...) are other wallets.
func toGlobalBalances(registry *symbolRegistry, balances krakenapi.ExtendedBalanceMap) types.BalanceMap {
	out := types.BalanceMap{}
	for key, b := range balances {
		if !isSpotBalanceKey(key) {
			continue
		}

		currency := registry.toGlobalCurrency(key)
		out[currency] = types.Balance{
			Currency:  currency,
			Available: b.Balance.Sub(b.HoldTrade),
			Locked:    b.HoldTrade,
		}
	}

	return out
}

// clientOrderIDPattern is the accepted format of cl_ord_id: a UUID, with or without dashes, or
// free ASCII text of at most 18 characters.
var clientOrderIDPattern = regexp.MustCompile(
	`^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9a-fA-F]{32}|[\x21-\x7e]{1,18})$`)

func validateClientOrderID(id string) error {
	if !clientOrderIDPattern.MatchString(id) {
		return fmt.Errorf("kraken: invalid client order id %q: it must be a UUID or at most 18 ASCII characters", id)
	}

	return nil
}
