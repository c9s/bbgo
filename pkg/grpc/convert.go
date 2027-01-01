package grpc

import (
	"fmt"
	"strconv"
	"strings"

	log "github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/bbgo"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/pb"
	"github.com/c9s/bbgo/pkg/types"
)

// ToSubscriptions converts a protobuf subscription into a types.Subscription; it returns an error for an unsupported channel.
func ToSubscriptions(sub *pb.Subscription) (types.Subscription, error) {
	switch sub.Channel {
	case pb.Channel_TRADE:
		return types.Subscription{
			Symbol:  sub.Symbol,
			Channel: types.MarketTradeChannel,
		}, nil

	case pb.Channel_BOOK:
		return types.Subscription{
			Symbol:  sub.Symbol,
			Channel: types.BookChannel,
			Options: types.SubscribeOptions{
				// the exchanges compare with the upper case constants and silently
				// use their default depth for a value they do not know
				Depth: types.Depth(strings.ToUpper(sub.Depth)),
			},
		}, nil

	case pb.Channel_KLINE:
		return types.Subscription{
			Symbol:  sub.Symbol,
			Channel: types.KLineChannel,
			Options: types.SubscribeOptions{
				Interval: types.Interval(sub.Interval),
			},
		}, nil
	}

	return types.Subscription{}, fmt.Errorf("unsupported subscription channel: %s", sub.Channel)
}

// TransPriceVolume converts a price/volume slice into protobuf price volumes.
func TransPriceVolume(srcPvs types.PriceVolumeSlice) (pvs []*pb.PriceVolume) {
	for _, srcPv := range srcPvs {
		pvs = append(pvs, &pb.PriceVolume{
			Price:  srcPv.Price.String(),
			Volume: srcPv.Volume.String(),
		})
	}
	return pvs
}

// TransBook converts an order book of the session into a protobuf book market data event.
func TransBook(session *bbgo.ExchangeSession, book types.SliceOrderBook, event pb.Event) *pb.MarketData {
	return &pb.MarketData{
		Session:  session.Name,
		Exchange: session.ExchangeName.String(),
		Symbol:   book.Symbol,
		Channel:  pb.Channel_BOOK,
		Event:    event,
		Depth: &pb.Depth{
			Exchange: session.ExchangeName.String(),
			Symbol:   book.Symbol,
			Asks:     TransPriceVolume(book.Asks),
			Bids:     TransPriceVolume(book.Bids),
		},
	}
}

// ToOrderType converts a protobuf order type into a types.OrderType, falling back to a limit order for unknown types.
func ToOrderType(orderType pb.OrderType) types.OrderType {
	switch orderType {
	case pb.OrderType_MARKET:
		return types.OrderTypeMarket
	case pb.OrderType_LIMIT:
		return types.OrderTypeLimit

	}

	log.Warnf("unexpected order type: %v", orderType)
	return types.OrderTypeLimit
}

// ToSide converts a protobuf side into a types.SideType, falling back to buy for unknown sides.
func ToSide(side pb.Side) types.SideType {
	switch side {
	case pb.Side_BUY:
		return types.SideTypeBuy
	case pb.Side_SELL:
		return types.SideTypeSell

	}

	log.Warnf("unexpected side type: %v", side)
	return types.SideTypeBuy
}

// ToTimeInForce converts a protobuf time in force into a types.TimeInForce; unspecified or unknown values map to an empty string (exchange default).
func ToTimeInForce(tif pb.TimeInForce) types.TimeInForce {
	switch tif {
	case pb.TimeInForce_GTC:
		return types.TimeInForceGTC
	case pb.TimeInForce_IOC:
		return types.TimeInForceIOC
	case pb.TimeInForce_FOK:
		return types.TimeInForceFOK
	case pb.TimeInForce_GTT:
		return types.TimeInForceGTT
	case pb.TimeInForce_TIME_IN_FORCE_UNSPECIFIED:
		return ""
	}

	log.Warnf("unexpected time in force: %v", tif)
	return ""
}

// TransTimeInForce converts a types.TimeInForce into a protobuf time in force, falling back to unspecified for unknown values.
func TransTimeInForce(tif types.TimeInForce) pb.TimeInForce {
	switch tif {
	case types.TimeInForceGTC:
		return pb.TimeInForce_GTC
	case types.TimeInForceIOC:
		return pb.TimeInForce_IOC
	case types.TimeInForceFOK:
		return pb.TimeInForce_FOK
	case types.TimeInForceGTT:
		return pb.TimeInForce_GTT
	}

	return pb.TimeInForce_TIME_IN_FORCE_UNSPECIFIED
}

// ToSideEffect converts a protobuf side effect into a types.MarginOrderSideEffectType, falling back to no side effect for unknown values.
func ToSideEffect(sideEffect pb.SideEffect) types.MarginOrderSideEffectType {
	switch sideEffect {
	case pb.SideEffect_NO_SIDE_EFFECT:
		return types.SideEffectTypeNoSideEffect
	case pb.SideEffect_MARGIN_BUY:
		return types.SideEffectTypeMarginBuy
	case pb.SideEffect_AUTO_REPAY:
		return types.SideEffectTypeAutoRepay
	case pb.SideEffect_AUTO_BORROW_REPAY:
		return types.SideEffectTypeAutoBorrowRepay
	}

	log.Warnf("unexpected side effect: %v", sideEffect)
	return types.SideEffectTypeNoSideEffect
}

// TransSideEffect converts a types.MarginOrderSideEffectType into a protobuf side effect, falling back to no side effect for empty or unknown values.
func TransSideEffect(sideEffect types.MarginOrderSideEffectType) pb.SideEffect {
	switch sideEffect {
	case types.SideEffectTypeMarginBuy:
		return pb.SideEffect_MARGIN_BUY
	case types.SideEffectTypeAutoRepay:
		return pb.SideEffect_AUTO_REPAY
	case types.SideEffectTypeAutoBorrowRepay:
		return pb.SideEffect_AUTO_BORROW_REPAY
	}

	return pb.SideEffect_NO_SIDE_EFFECT
}

// validateSubmitOrders returns an error if any order holds a value that
// ToSubmitOrders can not convert faithfully. The converters fall back to a
// default for the values they do not know, which is not acceptable for an order
// that is about to be placed: a stop order would be sent as a plain limit order.
func validateSubmitOrders(pbOrders []*pb.SubmitOrder) error {
	for i, o := range pbOrders {
		switch o.Side {
		case pb.Side_BUY, pb.Side_SELL:
		default:
			return fmt.Errorf("submit_orders[%d]: unsupported side: %s", i, o.Side)
		}

		switch o.OrderType {
		case pb.OrderType_MARKET, pb.OrderType_LIMIT:
		default:
			return fmt.Errorf("submit_orders[%d]: unsupported order type: %s", i, o.OrderType)
		}

		if _, ok := pb.TimeInForce_name[int32(o.TimeInForce)]; !ok {
			return fmt.Errorf("submit_orders[%d]: unsupported time in force: %s", i, o.TimeInForce)
		}

		if _, ok := pb.SideEffect_name[int32(o.SideEffect)]; !ok {
			return fmt.Errorf("submit_orders[%d]: unsupported side effect: %s", i, o.SideEffect)
		}

		for _, f := range []struct{ name, value string }{
			{"price", o.Price},
			{"quantity", o.Quantity},
			{"stop_price", o.StopPrice},
		} {
			if _, err := fixedpoint.NewFromString(f.value); err != nil {
				return fmt.Errorf("submit_orders[%d]: invalid %s %q: %w", i, f.name, f.value, err)
			}
		}
	}

	return nil
}

// ToSubmitOrders converts protobuf submit orders into types.SubmitOrder values.
// It panics if a price or a quantity is not a number.
func ToSubmitOrders(pbOrders []*pb.SubmitOrder) (submitOrders []types.SubmitOrder) {
	for _, pbOrder := range pbOrders {
		submitOrders = append(submitOrders, types.SubmitOrder{
			ClientOrderID:    pbOrder.ClientOrderId,
			Symbol:           pbOrder.Symbol,
			Side:             ToSide(pbOrder.Side),
			Type:             ToOrderType(pbOrder.OrderType),
			Price:            fixedpoint.MustNewFromString(pbOrder.Price),
			Quantity:         fixedpoint.MustNewFromString(pbOrder.Quantity),
			StopPrice:        fixedpoint.MustNewFromString(pbOrder.StopPrice),
			TimeInForce:      ToTimeInForce(pbOrder.TimeInForce),
			ReduceOnly:       pbOrder.ReduceOnly,
			MarginSideEffect: ToSideEffect(pbOrder.SideEffect),
		})
	}

	return submitOrders
}

// TransBalances converts the balances of the session into protobuf balances.
func TransBalances(session *bbgo.ExchangeSession, balances types.BalanceMap) (pbBalances []*pb.Balance) {
	for _, b := range balances {
		pbBalances = append(pbBalances, &pb.Balance{
			Exchange:  session.ExchangeName.String(),
			Currency:  b.Currency,
			Available: b.Available.String(),
			Locked:    b.Locked.String(),
		})
	}
	return pbBalances
}

// TransTrade converts a trade of the session into a protobuf trade.
func TransTrade(session *bbgo.ExchangeSession, trade types.Trade) *pb.Trade {
	return &pb.Trade{
		Session:       session.Name,
		Exchange:      trade.Exchange.String(),
		Symbol:        trade.Symbol,
		Id:            strconv.FormatUint(trade.ID, 10),
		Price:         trade.Price.String(),
		Quantity:      trade.Quantity.String(),
		CreatedAt:     trade.Time.UnixMilli(),
		Side:          TransSide(trade.Side),
		FeeCurrency:   trade.FeeCurrency,
		Fee:           trade.Fee.String(),
		Maker:         trade.IsMaker,
		OrderId:       trade.OrderID,
		QuoteQuantity: trade.QuoteQuantity.String(),
		Uuid:          optionalString(trade.OrderUUID),
	}
}

// TransMarketTrade converts a market trade of the session into a protobuf trade market data event.
func TransMarketTrade(session *bbgo.ExchangeSession, marketTrade types.Trade) *pb.MarketData {
	return &pb.MarketData{
		Session:  session.Name,
		Exchange: session.ExchangeName.String(),
		Symbol:   marketTrade.Symbol,
		Channel:  pb.Channel_TRADE,
		Event:    pb.Event_UPDATE,
		Trades: []*pb.Trade{
			{
				Exchange:      marketTrade.Exchange.String(),
				Symbol:        marketTrade.Symbol,
				Id:            strconv.FormatUint(marketTrade.ID, 10),
				Price:         marketTrade.Price.String(),
				Quantity:      marketTrade.Quantity.String(),
				CreatedAt:     marketTrade.Time.UnixMilli(),
				Side:          TransSide(marketTrade.Side),
				FeeCurrency:   marketTrade.FeeCurrency,
				Fee:           marketTrade.Fee.String(),
				Maker:         marketTrade.IsMaker,
				QuoteQuantity: marketTrade.QuoteQuantity.String(),
			},
		},
	}
}

// TransSide converts a types.SideType into a protobuf side, falling back to sell for unknown sides.
func TransSide(side types.SideType) pb.Side {
	switch side {
	case types.SideTypeBuy:
		return pb.Side_BUY
	case types.SideTypeSell:
		return pb.Side_SELL
	}

	return pb.Side_SELL
}

// TransOrderType converts a types.OrderType into a protobuf order type, falling back to limit for unknown types.
func TransOrderType(orderType types.OrderType) pb.OrderType {
	switch orderType {
	case types.OrderTypeLimit:
		return pb.OrderType_LIMIT
	case types.OrderTypeMarket:
		return pb.OrderType_MARKET
	case types.OrderTypeStopLimit:
		return pb.OrderType_STOP_LIMIT
	case types.OrderTypeStopMarket:
		return pb.OrderType_STOP_MARKET
	}

	return pb.OrderType_LIMIT
}

// TransOrder converts an order into a protobuf order.
func TransOrder(session *bbgo.ExchangeSession, order types.Order) *pb.Order {
	return &pb.Order{
		Exchange:         order.Exchange.String(),
		Symbol:           order.Symbol,
		Id:               strconv.FormatUint(order.OrderID, 10),
		Side:             TransSide(order.Side),
		OrderType:        TransOrderType(order.Type),
		Price:            order.Price.String(),
		StopPrice:        order.StopPrice.String(),
		Status:           string(order.Status),
		CreatedAt:        order.CreationTime.UnixMilli(),
		Quantity:         order.Quantity.String(),
		ExecutedQuantity: order.ExecutedQuantity.String(),
		ClientOrderId:    order.ClientOrderID,
		GroupId:          int64(order.GroupID),
		ReduceOnly:       order.ReduceOnly,
		TimeInForce:      TransTimeInForce(order.TimeInForce),
		SideEffect:       TransSideEffect(order.MarginSideEffect),
		AveragePrice:     order.AveragePrice.String(),
		UpdatedAt:        order.UpdateTime.UnixMilli(),
		IsWorking:        order.IsWorking,
		Uuid:             optionalString(order.UUID),
	}
}

// optionalString returns a pointer to s for a proto3 optional field, or nil when s is empty.
func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// TransKLine converts a kline of the session into a protobuf kline.
func TransKLine(session *bbgo.ExchangeSession, kline types.KLine) *pb.KLine {
	return &pb.KLine{
		Session:     session.Name,
		Exchange:    kline.Exchange.String(),
		Symbol:      kline.Symbol,
		Open:        kline.Open.String(),
		High:        kline.High.String(),
		Low:         kline.Low.String(),
		Close:       kline.Close.String(),
		Volume:      kline.Volume.String(),
		QuoteVolume: kline.QuoteVolume.String(),
		StartTime:   kline.StartTime.UnixMilli(),
		EndTime:     kline.EndTime.UnixMilli(),
		Closed:      kline.Closed,
	}
}

// TransKLineResponse converts a kline of the session into a protobuf kline market data event.
func TransKLineResponse(session *bbgo.ExchangeSession, kline types.KLine) *pb.MarketData {
	return &pb.MarketData{
		Session:      session.Name,
		Exchange:     kline.Exchange.String(),
		Symbol:       kline.Symbol,
		Channel:      pb.Channel_KLINE,
		Event:        pb.Event_UPDATE,
		Kline:        TransKLine(session, kline),
		SubscribedAt: 0,
	}
}
