package krakenfutures

import (
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/krakenfutures/krakenfuturesapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// SupportedIntervals are the resolutions of the charts api, in seconds.
var SupportedIntervals = map[types.Interval]int{
	types.Interval1m:  60,
	types.Interval5m:  5 * 60,
	types.Interval15m: 15 * 60,
	types.Interval30m: 30 * 60,
	types.Interval1h:  60 * 60,
	types.Interval4h:  4 * 60 * 60,
	types.Interval12h: 12 * 60 * 60,
	types.Interval1d:  24 * 60 * 60,
	types.Interval1w:  7 * 24 * 60 * 60,
}

func toLocalResolution(interval types.Interval) (krakenfuturesapi.Resolution, error) {
	switch interval {
	case types.Interval1m:
		return krakenfuturesapi.Resolution1m, nil
	case types.Interval5m:
		return krakenfuturesapi.Resolution5m, nil
	case types.Interval15m:
		return krakenfuturesapi.Resolution15m, nil
	case types.Interval30m:
		return krakenfuturesapi.Resolution30m, nil
	case types.Interval1h:
		return krakenfuturesapi.Resolution1h, nil
	case types.Interval4h:
		return krakenfuturesapi.Resolution4h, nil
	case types.Interval12h:
		return krakenfuturesapi.Resolution12h, nil
	case types.Interval1d:
		return krakenfuturesapi.Resolution1d, nil
	case types.Interval1w:
		return krakenfuturesapi.Resolution1w, nil
	}

	return "", fmt.Errorf("krakenfutures: unsupported interval %s", interval)
}

// hashStringID maps a Kraken UUID onto the numeric id bbgo keys orders and trades by. The UUID
// itself is kept in Order.UUID / Trade.OrderUUID.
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

// toGlobalMarket converts a perpetual into a market. The size step is 10^-precision, where the
// precision can be negative (PF_PEPEUSD: -3, sizes in multiples of 1000).
func toGlobalMarket(i krakenfuturesapi.Instrument) types.Market {
	step := fixedpoint.NewFromFloat(math.Pow10(-i.ContractValueTradePrecision))
	volumePrecision := i.ContractValueTradePrecision
	if volumePrecision < 0 {
		volumePrecision = 0
	}

	return types.Market{
		Exchange:        types.ExchangeKrakenFutures,
		Symbol:          toGlobalSymbolOf(i),
		LocalSymbol:     i.Symbol,
		BaseCurrency:    toGlobalCurrency(i.Base),
		QuoteCurrency:   toGlobalCurrency(i.Quote),
		PricePrecision:  precisionFromStep(i.TickSize),
		VolumePrecision: volumePrecision,
		TickSize:        i.TickSize,
		StepSize:        step,
		MinQuantity:     step,
		MinPrice:        i.TickSize,
	}
}

func toGlobalTicker(t krakenfuturesapi.Ticker) types.Ticker {
	var ts time.Time
	if t.LastTime != nil {
		ts = *t.LastTime
	}

	return types.Ticker{
		Time:   ts,
		Volume: t.Vol24h,
		Last:   t.Last,
		Open:   t.Open24h,
		High:   t.High24h,
		Low:    t.Low24h,
		Buy:    t.Bid,
		Sell:   t.Ask,
	}
}

func toGlobalKLine(symbol string, interval types.Interval, c krakenfuturesapi.Candle, now time.Time) types.KLine {
	start := c.Time.Time()
	end := start.Add(interval.Duration() - time.Millisecond)

	return types.KLine{
		Exchange:    types.ExchangeKrakenFutures,
		Symbol:      symbol,
		StartTime:   types.Time(start),
		EndTime:     types.Time(end),
		Interval:    interval,
		Open:        c.Open,
		Close:       c.Close,
		High:        c.High,
		Low:         c.Low,
		Volume:      c.Volume,
		QuoteVolume: c.Volume.Mul(c.Close),
		Closed:      !end.After(now),
	}
}

func toGlobalSide(side string) types.SideType {
	switch strings.ToLower(side) {
	case "buy":
		return types.SideTypeBuy
	case "sell":
		return types.SideTypeSell
	}

	return types.SideType(strings.ToUpper(side))
}

func toLocalSide(side types.SideType) (krakenfuturesapi.Side, error) {
	switch side {
	case types.SideTypeBuy:
		return krakenfuturesapi.SideBuy, nil
	case types.SideTypeSell:
		return krakenfuturesapi.SideSell, nil
	}

	return "", fmt.Errorf("krakenfutures: unsupported side %q", side)
}

// toGlobalOrderType converts the order types the /derivatives api and the history api report:
// lmt / Limit, post / Post, ioc / IoC, mkt / Market, stp / stop / Stop, take_profit.
func toGlobalOrderType(orderType string, hasStopPrice bool) types.OrderType {
	switch strings.ToLower(orderType) {
	case "lmt", "limit", "ioc", "fok":
		return types.OrderTypeLimit
	case "post":
		return types.OrderTypeLimitMaker
	case "mkt", "market":
		return types.OrderTypeMarket
	case "stp", "stop":
		return types.OrderTypeStopLimit
	case "take_profit", "takeprofit":
		return types.OrderTypeTakeProfit
	}

	if hasStopPrice {
		return types.OrderTypeStopLimit
	}

	return types.OrderTypeLimit
}

func toGlobalTimeInForce(orderType string) types.TimeInForce {
	switch strings.ToLower(orderType) {
	case "ioc", "mkt", "market":
		return types.TimeInForceIOC
	case "fok":
		return types.TimeInForceFOK
	}

	return types.TimeInForceGTC
}

// toGlobalOpenOrder converts an entry of /openorders.
func toGlobalOpenOrder(symbol string, o krakenfuturesapi.OpenOrder) types.Order {
	quantity := o.FilledSize.Add(o.UnfilledSize)

	status := types.OrderStatusNew
	if o.Status == "partiallyFilled" || o.FilledSize.Sign() > 0 {
		status = types.OrderStatusPartiallyFilled
	}

	order := types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: o.CliOrdID,
			Symbol:        symbol,
			Side:          toGlobalSide(string(o.Side)),
			Type:          toGlobalOrderType(o.OrderType, o.StopPrice.Sign() > 0),
			Quantity:      quantity,
			Price:         o.LimitPrice,
			StopPrice:     o.StopPrice,
			TimeInForce:   types.TimeInForceGTC,
			ReduceOnly:    o.ReduceOnly,
		},
		Exchange:         types.ExchangeKrakenFutures,
		OrderID:          hashStringID(o.OrderID),
		UUID:             o.OrderID,
		Status:           status,
		OriginalStatus:   o.Status,
		ExecutedQuantity: o.FilledSize,
		IsWorking:        true,
		IsFutures:        true,
	}

	if o.ReceivedTime != nil {
		order.CreationTime = types.Time(*o.ReceivedTime)
	}

	if o.LastUpdateTime != nil {
		order.UpdateTime = types.Time(*o.LastUpdateTime)
	}

	return order
}

// toGlobalOrderStatus converts the status of /orders/status.
func toGlobalOrderStatus(status string, filled fixedpoint.Value) (types.OrderStatus, bool) {
	switch status {
	case krakenfuturesapi.OrderStatusEnteredBook:
		if filled.Sign() > 0 {
			return types.OrderStatusPartiallyFilled, true
		}
		return types.OrderStatusNew, true

	case krakenfuturesapi.OrderStatusTriggerPlaced:
		return types.OrderStatusNew, true

	case krakenfuturesapi.OrderStatusFullyExecuted:
		return types.OrderStatusFilled, false

	case krakenfuturesapi.OrderStatusCancelled:
		return types.OrderStatusCanceled, false

	case krakenfuturesapi.OrderStatusRejected, krakenfuturesapi.OrderStatusTriggerActivationFailure:
		return types.OrderStatusRejected, false
	}

	return types.OrderStatus(status), false
}

// toGlobalStatusOrder converts an entry of /orders/status.
func toGlobalStatusOrder(symbol string, s krakenfuturesapi.OrderStatus) types.Order {
	o := s.Order
	status, working := toGlobalOrderStatus(s.Status, o.Filled)

	order := types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: o.CliOrdID,
			Symbol:        symbol,
			Side:          toGlobalSide(string(o.Side)),
			Type:          types.OrderTypeLimit,
			Quantity:      o.Quantity,
			Price:         o.LimitPrice,
			TimeInForce:   types.TimeInForceGTC,
			ReduceOnly:    o.ReduceOnly,
		},
		Exchange:         types.ExchangeKrakenFutures,
		OrderID:          hashStringID(o.OrderID),
		UUID:             o.OrderID,
		Status:           status,
		OriginalStatus:   s.Status,
		ExecutedQuantity: o.Filled,
		IsWorking:        working,
		IsFutures:        true,
	}

	if o.PriceTriggerOptions != nil {
		order.Type = types.OrderTypeStopLimit
		order.StopPrice = o.PriceTriggerOptions.TriggerPrice
	}

	if o.Timestamp != nil {
		order.CreationTime = types.Time(*o.Timestamp)
	}

	if o.LastUpdateTimestamp != nil {
		order.UpdateTime = types.Time(*o.LastUpdateTimestamp)
	}

	return order
}

// toGlobalHistoryOrder converts an order of the history api, with the status of the event that
// reported it.
func toGlobalHistoryOrder(symbol string, o krakenfuturesapi.HistoryOrder, status types.OrderStatus) types.Order {
	return types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: o.ClientID,
			Symbol:        symbol,
			Side:          toGlobalSide(o.Direction),
			Type:          toGlobalOrderType(o.OrderType, false),
			Quantity:      o.Quantity,
			Price:         o.LimitPrice,
			TimeInForce:   toGlobalTimeInForce(o.OrderType),
			ReduceOnly:    o.ReduceOnly,
		},
		Exchange:         types.ExchangeKrakenFutures,
		OrderID:          hashStringID(o.UID),
		UUID:             o.UID,
		Status:           status,
		OriginalStatus:   string(status),
		ExecutedQuantity: o.Filled,
		IsWorking:        status == types.OrderStatusNew || status == types.OrderStatusPartiallyFilled,
		IsFutures:        true,
		CreationTime:     types.Time(o.Timestamp.Time()),
		UpdateTime:       types.Time(o.LastUpdateTimestamp.Time()),
	}
}

// toGlobalTrade converts an execution of the history api. The fee of the flexible_futures
// contracts is charged in USD, the quote currency.
func toGlobalTrade(symbol, feeCurrency string, e krakenfuturesapi.HistoryExecution) types.Trade {
	side := toGlobalSide(e.Order.Direction)

	return types.Trade{
		ID:            hashStringID(e.UID),
		OrderID:       hashStringID(e.Order.UID),
		OrderUUID:     e.Order.UID,
		Exchange:      types.ExchangeKrakenFutures,
		Price:         e.Price,
		Quantity:      e.Quantity,
		QuoteQuantity: e.Price.Mul(e.Quantity),
		Symbol:        symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       e.ExecutionType == "maker",
		Time:          types.Time(e.Timestamp.Time()),
		Fee:           e.OrderData.Fee,
		FeeCurrency:   feeCurrency,
		IsFutures:     true,
	}
}

// toGlobalBalances converts the multi-collateral wallet. Available is the margin available for
// trading in the currency; the rest of the quantity is counted as locked.
func toGlobalBalances(flex *krakenfuturesapi.FlexAccount) types.BalanceMap {
	balances := types.BalanceMap{}
	if flex == nil {
		return balances
	}

	for code, c := range flex.Currencies {
		currency := toGlobalCurrency(code)

		available := fixedpoint.Min(c.Available, c.Quantity)
		if available.Sign() < 0 {
			available = fixedpoint.Zero
		}

		balances[currency] = types.Balance{
			Currency:  currency,
			Available: available,
			Locked:    c.Quantity.Sub(available),
		}
	}

	return balances
}
