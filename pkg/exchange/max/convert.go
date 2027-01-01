package max

import (
	"fmt"
	"sort"
	"strings"
	"time"

	max "github.com/c9s/bbgo/pkg/exchange/max/maxapi"
	v3 "github.com/c9s/bbgo/pkg/exchange/max/maxapi/v3"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func toGlobalNetwork(network string) (out string) {
	out = network
	parts := strings.SplitN(network, "-", 2)
	if len(parts) > 0 {
		out = parts[0]
	}

	out = strings.ToUpper(out)
	return out
}

func toGlobalCurrency(currency string) string {
	return strings.ToUpper(currency)
}

func toLocalCurrency(currency string) string {
	return strings.ToLower(currency)
}

func toLocalSymbol(symbol string) string {
	return strings.ToLower(symbol)
}

func toGlobalSymbol(symbol string) string {
	return strings.ToUpper(symbol)
}

func toLocalSideType(side types.SideType) string {
	return strings.ToLower(string(side))
}

func toGlobalSideType(v string) types.SideType {
	switch strings.ToLower(v) {
	case "bid", "buy":
		return types.SideTypeBuy

	case "ask", "sell":
		return types.SideTypeSell

	case "self-trade":
		return types.SideTypeSelf

	}

	return types.SideType(v)
}

func toGlobalRewards(maxRewards []v3.Reward) []types.Reward {
	// convert to global reward
	var rewards []types.Reward
	for _, r := range maxRewards {
		rewards = append(rewards, types.Reward{
			UUID:      r.UUID,
			Exchange:  types.ExchangeMax,
			Type:      types.RewardType(r.Type),
			Currency:  toGlobalCurrency(r.Currency),
			Quantity:  r.Amount,
			Note:      r.Note,
			CreatedAt: types.Time(r.CreatedAt.Time()),
		})
	}

	return rewards
}

func toGlobalOrderStatus(
	orderState v3.OrderState, executedVolume, remainingVolume fixedpoint.Value,
) types.OrderStatus {
	switch orderState {

	case v3.OrderStateCancel:
		return types.OrderStatusCanceled

	case v3.OrderStateFinalizing, v3.OrderStateDone:
		if executedVolume.IsZero() {
			return types.OrderStatusCanceled
		} else if remainingVolume.IsZero() {
			return types.OrderStatusFilled
		}

		return types.OrderStatusFilled

	case v3.OrderStateWait:
		if executedVolume.Sign() > 0 && remainingVolume.Sign() > 0 {
			return types.OrderStatusPartiallyFilled
		}

		return types.OrderStatusNew

	case v3.OrderStateConvert:
		if executedVolume.Sign() > 0 && remainingVolume.Sign() > 0 {
			return types.OrderStatusPartiallyFilled
		}

		return types.OrderStatusNew

	case v3.OrderStateFailed:
		return types.OrderStatusRejected

	}

	log.Errorf("can not convert MAX exchange order status, unknown order state: %q", orderState)
	return types.OrderStatus(orderState)
}

func toGlobalOrderType(orderType v3.OrderType) types.OrderType {
	switch orderType {
	case v3.OrderTypeLimit:
		return types.OrderTypeLimit

	case v3.OrderTypeMarket:
		return types.OrderTypeMarket

	case v3.OrderTypeStopLimit:
		return types.OrderTypeStopLimit

	case v3.OrderTypeStopMarket:
		return types.OrderTypeStopMarket

	case v3.OrderTypeIOCLimit:
		return types.OrderTypeLimit

	case v3.OrderTypePostOnly:
		return types.OrderTypeLimitMaker

	}

	log.Errorf("order convert error, unknown order type: %v", orderType)
	return types.OrderType(orderType)
}

func toLocalOrderType(orderType types.OrderType) (v3.OrderType, error) {
	switch orderType {

	case types.OrderTypeStopLimit:
		return v3.OrderTypeStopLimit, nil

	case types.OrderTypeStopMarket:
		return v3.OrderTypeStopMarket, nil

	case types.OrderTypeLimitMaker:
		return v3.OrderTypePostOnly, nil

	case types.OrderTypeLimit:
		return v3.OrderTypeLimit, nil

	case types.OrderTypeMarket:
		return v3.OrderTypeMarket, nil
	}

	return "", fmt.Errorf("order type %s not supported", orderType)
}

func toGlobalOrders(maxOrders []v3.Order) (orders []types.Order, err error) {
	for _, localOrder := range maxOrders {
		o, err := toGlobalOrder(localOrder)
		if err != nil {
			log.WithError(err).Error("order convert error")
		} else {
			orders = append(orders, *o)
		}
	}

	return orders, err
}

func toGlobalOrder(maxOrder v3.Order) (*types.Order, error) {
	executedVolume := maxOrder.ExecutedVolume
	remainingVolume := maxOrder.RemainingVolume
	isMargin := maxOrder.WalletType == v3.WalletTypeMargin
	timeInForce := types.TimeInForceGTC
	if maxOrder.OrderType == v3.OrderTypeIOCLimit {
		timeInForce = types.TimeInForceIOC
	}
	return &types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: maxOrder.ClientOID,
			Symbol:        toGlobalSymbol(maxOrder.Market),
			Side:          toGlobalSideType(maxOrder.Side),
			Type:          toGlobalOrderType(maxOrder.OrderType),
			Quantity:      maxOrder.Volume,
			Price:         maxOrder.Price,
			TimeInForce:   timeInForce,
			GroupID:       maxOrder.GroupID,
		},
		Exchange:         types.ExchangeMax,
		IsWorking:        maxOrder.State == v3.OrderStateWait,
		OrderID:          maxOrder.ID,
		Status:           toGlobalOrderStatus(maxOrder.State, executedVolume, remainingVolume),
		OriginalStatus:   string(maxOrder.State),
		ExecutedQuantity: executedVolume,
		CreationTime:     types.Time(maxOrder.CreatedAt.Time()),
		UpdateTime:       types.Time(maxOrder.UpdatedAt.Time()),
		IsMargin:         isMargin,
		IsIsolated:       false, // isolated margin is not supported
	}, nil
}

func toGlobalTradeV3(t v3.Trade) ([]types.Trade, error) {
	var trades []types.Trade
	isMargin := t.WalletType == v3.WalletTypeMargin
	side := toGlobalSideType(t.Side)

	fee := fixedpoint.Zero
	if t.Fee != nil {
		fee = *t.Fee
	}

	trade := types.Trade{
		ID:            t.ID,
		OrderID:       t.OrderID,
		Price:         t.Price,
		Symbol:        toGlobalSymbol(t.Market),
		Exchange:      types.ExchangeMax,
		Quantity:      t.Volume,
		Side:          side,
		IsBuyer:       t.IsBuyer(),
		IsMaker:       t.IsMaker(),
		Fee:           fee,
		FeeProcessing: t.Fee == nil,
		FeeCurrency:   toGlobalCurrency(t.FeeCurrency),
		FeeDiscounted: t.FeeDiscounted,
		QuoteQuantity: t.Funds,
		Time:          types.Time(t.CreatedAt),
		IsMargin:      isMargin,
		IsIsolated:    false,
		IsFutures:     false,
	}

	if t.Side == "self-trade" {
		trade.Side = types.SideTypeSell

		// create trade for bid
		bidTrade := trade
		bidTrade.Side = types.SideTypeBuy
		bidTrade.OrderID = t.SelfTradeBidOrderID
		bidTrade.Fee = t.SelfTradeBidFee
		bidTrade.FeeCurrency = toGlobalCurrency(t.SelfTradeBidFeeCurrency)
		bidTrade.FeeDiscounted = t.SelfTradeBidFeeDiscounted
		bidTrade.IsBuyer = !trade.IsBuyer
		bidTrade.IsMaker = !trade.IsMaker
		trades = append(trades, bidTrade)
	}

	trades = append(trades, trade)

	return trades, nil
}

func toGlobalDepositStatus(a v3.DepositState) types.DepositStatus {
	switch a {
	case v3.DepositStateFailed: // v3 state
		return types.DepositRejected
	case v3.DepositStateProcessing: // v3 states
		return types.DepositPending
	case v3.DepositStateDone: // v3 states
		return types.DepositSuccess
	case v3.DepositStateCanceled:
		return types.DepositCancelled
	}

	// other states goes to this
	log.Errorf("unsupported deposit state %q from max exchange", a)
	return types.DepositStatus(a)
}

// toGlobalMarketTrade converts a public trade of the websocket. MAX sends no
// trade ID on this channel, so the ID is zero.
//
// The trend is the direction of the taker: "up" trades execute at the best ask
// and "down" trades at the best bid. The "side" of the same trade in the REST
// API is the opposite, it is the side of the maker.
func toGlobalMarketTrade(market string, t max.TradeEntry) (types.Trade, error) {
	var side types.SideType
	switch t.Trend {
	case "up":
		side = types.SideTypeBuy
	case "down":
		side = types.SideTypeSell
	default:
		return types.Trade{}, fmt.Errorf("unexpected trade trend: %q", t.Trend)
	}

	price, err := fixedpoint.NewFromString(t.Price)
	if err != nil {
		return types.Trade{}, fmt.Errorf("unexpected trade price %q: %w", t.Price, err)
	}

	quantity, err := fixedpoint.NewFromString(t.Volume)
	if err != nil {
		return types.Trade{}, fmt.Errorf("unexpected trade volume %q: %w", t.Volume, err)
	}

	return types.Trade{
		Exchange:      types.ExchangeMax,
		Symbol:        toGlobalSymbol(market),
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		Price:         price,
		Quantity:      quantity,
		QuoteQuantity: price.Mul(quantity),
		Time:          types.Time(t.Time()),
	}, nil
}

func convertWebSocketTrade(t max.TradeUpdate) (*types.Trade, error) {
	// skip trade ID that is the same. however this should not happen
	var side = toGlobalSideType(t.Side)

	return &types.Trade{
		ID:            t.ID,
		OrderID:       t.OrderID,
		Symbol:        toGlobalSymbol(t.Market),
		Exchange:      types.ExchangeMax,
		Price:         t.Price,
		Quantity:      t.Volume,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       t.Maker,
		Fee:           t.Fee,
		FeeCurrency:   toGlobalCurrency(t.FeeCurrency),
		FeeDiscounted: t.FeeDiscounted,
		QuoteQuantity: t.Funds,
		Time:          types.Time(t.Timestamp.Time()),
	}, nil
}

func convertWebSocketOrderUpdate(u max.OrderUpdate) (*types.Order, error) {
	timeInForce := types.TimeInForceGTC
	if u.OrderType == v3.OrderTypeIOCLimit {
		timeInForce = types.TimeInForceIOC
	}

	return &types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: u.ClientOID,
			Symbol:        toGlobalSymbol(u.Market),
			Side:          toGlobalSideType(u.Side),
			Type:          toGlobalOrderType(u.OrderType),
			Quantity:      u.Volume,
			Price:         u.Price,
			StopPrice:     u.StopPrice,
			TimeInForce:   timeInForce,
			GroupID:       u.GroupID,
		},
		Exchange:         types.ExchangeMax,
		OrderID:          u.ID,
		Status:           toGlobalOrderStatus(u.State, u.ExecutedVolume, u.RemainingVolume),
		ExecutedQuantity: u.ExecutedVolume,
		CreationTime:     types.Time(time.Unix(0, u.CreatedAtMs*int64(time.Millisecond))),
		UpdateTime:       types.Time(time.Unix(0, u.UpdateTime*int64(time.Millisecond))),
	}, nil
}

func convertWithdrawStatus(state v3.WithdrawState) types.WithdrawStatus {
	switch state {

	case v3.WithdrawStateProcessing:
		return types.WithdrawStatusSent

	case v3.WithdrawStateDone:
		return types.WithdrawStatusCompleted

	case v3.WithdrawStateFailed:
		return types.WithdrawStatusFailed

	case v3.WithdrawStateCanceled:
		return types.WithdrawStatusCancelled

	}

	return types.WithdrawStatus(state)
}

func convertDepth(symbol string, depth *v3.Depth) (snapshot types.SliceOrderBook, finalUpdateID int64, err error) {
	snapshot.Symbol = toGlobalSymbol(symbol)
	snapshot.Time = time.Unix(depth.Timestamp, 0)
	snapshot.LastUpdateId = depth.LastUpdateId

	finalUpdateID = depth.LastUpdateId
	for _, entry := range depth.Bids {
		snapshot.Bids = append(snapshot.Bids, types.PriceVolume{Price: entry[0], Volume: entry[1]})
	}
	sort.Slice(
		snapshot.Bids,
		func(i, j int) bool {
			return snapshot.Bids[i].Price.Compare(snapshot.Bids[j].Price) > 0
		},
	)

	for _, entry := range depth.Asks {
		snapshot.Asks = append(snapshot.Asks, types.PriceVolume{Price: entry[0], Volume: entry[1]})
	}
	sort.Slice(
		snapshot.Asks,
		func(i, j int) bool {
			return snapshot.Asks[i].Price.Compare(snapshot.Asks[j].Price) < 0
		},
	)

	return snapshot, finalUpdateID, err
}

func toGlobalKLines(
	data []v3.KLineData, symbol string, period v3.Period, interval types.Interval, until *time.Time,
) ([]types.KLine, error) {
	var kLines []types.KLine
	for _, slice := range data {
		ts := int64(slice[0])
		startTime := time.Unix(ts, 0)
		endTime := startTime.Add(time.Duration(period)*time.Minute - time.Millisecond)
		isClosed := time.Now().Before(endTime)

		if until != nil && startTime.After(*until) {
			break
		}

		kLines = append(kLines, types.KLine{
			Exchange:  types.ExchangeMax,
			Symbol:    symbol,
			Interval:  interval,
			StartTime: types.Time(startTime),
			EndTime:   types.Time(endTime),
			Open:      fixedpoint.NewFromFloat(slice[1]),
			High:      fixedpoint.NewFromFloat(slice[2]),
			Low:       fixedpoint.NewFromFloat(slice[3]),
			Close:     fixedpoint.NewFromFloat(slice[4]),
			Volume:    fixedpoint.NewFromFloat(slice[5]),
			Closed:    isClosed,
		})
	}
	return kLines, nil

}
