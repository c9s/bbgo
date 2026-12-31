package binance

import (
	"fmt"
	"strconv"
	"time"

	"github.com/adshao/go-binance/v2/futures"
	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/pkg/errors"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func toGlobalFuturesAccountInfo(account *binanceapi.FuturesAccount, risks []binanceapi.FuturesPositionRisk) *types.FuturesAccount {
	return &types.FuturesAccount{
		Assets:                      toGlobalFuturesUserAssets(account.Assets),
		Positions:                   toGlobalFuturesPositions(account.Positions, risks),
		TotalInitialMargin:          account.TotalInitialMargin,
		TotalMaintMargin:            account.TotalMaintMargin,
		TotalWalletBalance:          account.TotalWalletBalance,
		TotalMarginBalance:          account.TotalMarginBalance,
		TotalOpenOrderInitialMargin: account.TotalOpenOrderInitialMargin,
		TotalPositionInitialMargin:  account.TotalPositionInitialMargin,
		TotalUnrealizedProfit:       account.TotalUnrealizedProfit,

		AvailableBalance: account.AvailableBalance,
	}
}

func toGlobalFuturesPositions(futuresPositions []binanceapi.FuturesAccountPosition, risks []binanceapi.FuturesPositionRisk) types.FuturesPositionMap {
	riskMap := make(map[types.PositionKey]types.PositionRisk)
	if len(risks) > 0 {
		for _, risk := range toGlobalPositionRisk(risks) {
			riskMap[types.NewPositionKey(risk.Symbol, risk.PositionSide)] = risk
		}
	}

	retFuturesPositions := make(types.FuturesPositionMap)
	for _, futuresPosition := range futuresPositions {
		position := types.FuturesPosition{
			Isolated:     futuresPosition.Isolated,
			AverageCost:  futuresPosition.EntryPrice,
			Base:         futuresPosition.PositionAmt,
			Quote:        futuresPosition.Notional,
			PositionSide: toGlobalPositionSide(futuresPosition.PositionSide),
			Symbol:       futuresPosition.Symbol,
			UpdateTime:   futuresPosition.UpdateTime,
			PositionRisk: &types.PositionRisk{
				Leverage: futuresPosition.Leverage,
			},
		}

		posKey := types.NewPositionKey(futuresPosition.Symbol, position.PositionSide)
		if risk, exists := riskMap[posKey]; exists {
			risk.Leverage = futuresPosition.Leverage
			position.PositionRisk = &risk
		}

		retFuturesPositions[posKey] = position
	}

	return retFuturesPositions
}

func toGlobalFuturesUserAssets(assets []binanceapi.FuturesAccountAsset) (retAssets types.FuturesAssetMap) {
	retFuturesAssets := make(types.FuturesAssetMap)
	for _, futuresAsset := range assets {
		retFuturesAssets[futuresAsset.Asset] = types.FuturesUserAsset{
			Asset:                  futuresAsset.Asset,
			InitialMargin:          futuresAsset.InitialMargin,
			MaintMargin:            futuresAsset.MaintMargin,
			MarginBalance:          futuresAsset.MarginBalance,
			MaxWithdrawAmount:      futuresAsset.MaxWithdrawAmount,
			OpenOrderInitialMargin: futuresAsset.OpenOrderInitialMargin,
			PositionInitialMargin:  futuresAsset.PositionInitialMargin,
			UnrealizedProfit:       futuresAsset.UnrealizedProfit,
			WalletBalance:          futuresAsset.WalletBalance,
		}
	}

	return retFuturesAssets
}

func toLocalFuturesOrderType(orderType types.OrderType) (futures.OrderType, error) {
	switch orderType {

	// case types.OrderTypeLimitMaker:
	// 	return futures.OrderTypeLimitMaker, nil //TODO

	case types.OrderTypeLimit, types.OrderTypeLimitMaker:
		return futures.OrderTypeLimit, nil

	case types.OrderTypeMarket:
		return futures.OrderTypeMarket, nil
	}

	return "", fmt.Errorf("can not convert to local order, order type %s not supported", orderType)
}

// isAlgoOrderType checks if the order type is an Algo order type (conditional order)
func isAlgoOrderType(orderType types.OrderType) bool {
	switch orderType {
	case types.OrderTypeStopLimit,
		types.OrderTypeStopMarket,
		types.OrderTypeTakeProfit,
		types.OrderTypeTakeProfitMarket,
		types.OrderTypeTrailingStopMarket:
		return true
	default:
		return false
	}
}

func toLocalFuturesAlgoOrderType(orderType types.OrderType) (futures.AlgoOrderType, error) {
	switch orderType {
	case types.OrderTypeStopLimit:
		return futures.AlgoOrderTypeStop, nil

	case types.OrderTypeStopMarket:
		return futures.AlgoOrderTypeStopMarket, nil

	case types.OrderTypeTakeProfit:
		return futures.AlgoOrderTypeTakeProfit, nil

	case types.OrderTypeTakeProfitMarket:
		return futures.AlgoOrderTypeTakeProfitMarket, nil
	}

	return "", fmt.Errorf("can not convert to local order, order type %s not supported", orderType)
}

// toGlobalFuturesOrders converts a slice of futures orders (regular or algo) to global orders
func toGlobalFuturesOrders[T FuturesOrderConstraint](futuresOrders []T, isIsolated bool) (orders []types.Order, err error) {
	for _, futuresOrder := range futuresOrders {
		order, err := toGlobalFuturesOrder(futuresOrder, isIsolated)
		if err != nil {
			return orders, err
		}

		orders = append(orders, *order)
	}

	return orders, nil
}

// FuturesOrderConstraint is a type constraint that limits to *futures.Order, *futures.CreateAlgoOrderResp, or futures.GetAlgoOrderResp
type FuturesOrderConstraint interface {
	*futures.Order | *futures.CreateAlgoOrderResp | futures.GetAlgoOrderResp | *futures.GetAlgoOrderResp
}

// toGlobalFuturesOrder converts both *futures.Order and *futures.CreateAlgoOrderResp to types.Order
func toGlobalFuturesOrder[T FuturesOrderConstraint](orderSource T, isIsolated bool) (*types.Order, error) {
	var (
		clientOrderID    string
		symbol           string
		side             futures.SideType
		orderType        any
		reduceOnly       bool
		closePosition    bool
		origQuantity     string
		stopPrice        string
		price            string
		avgPrice         string
		timeInForce      futures.TimeInForceType
		orderID          int64
		actualOrderId    uint64
		status           futures.OrderStatusType
		executedQuantity string
		time             int64
		updateTime       int64
	)

	// Extract fields based on type
	switch o := any(orderSource).(type) {
	case *futures.Order:
		clientOrderID = o.ClientOrderID
		symbol = o.Symbol
		side = o.Side
		orderType = o.Type
		reduceOnly = o.ReduceOnly
		closePosition = o.ClosePosition
		origQuantity = o.OrigQuantity
		stopPrice = o.StopPrice
		price = o.Price
		avgPrice = o.AvgPrice
		timeInForce = o.TimeInForce
		orderID = o.OrderID
		status = o.Status
		executedQuantity = o.ExecutedQuantity
		time = o.Time
		updateTime = o.UpdateTime
	case *futures.CreateAlgoOrderResp:
		clientOrderID = o.ClientAlgoId
		symbol = o.Symbol
		side = o.Side
		orderType = o.OrderType
		reduceOnly = o.ReduceOnly
		closePosition = o.ClosePosition
		origQuantity = o.Quantity
		stopPrice = o.TriggerPrice
		price = o.Price
		avgPrice = "" // CreateAlgoOrderResp doesn't have AvgPrice
		timeInForce = o.TimeInForce
		orderID = o.AlgoId
		status = futures.OrderStatusType(o.AlgoStatus)
		executedQuantity = "0" // CreateAlgoOrderResp doesn't have ExecutedQuantity
		time = o.CreateTime
		updateTime = o.UpdateTime
	case futures.GetAlgoOrderResp:
	case *futures.GetAlgoOrderResp:
		// GetAlgoOrderResp has the same structure as CreateAlgoOrderResp
		clientOrderID = o.ClientAlgoId
		symbol = o.Symbol
		side = o.Side
		orderType = o.OrderType
		reduceOnly = o.ReduceOnly
		closePosition = o.ClosePosition
		origQuantity = o.Quantity
		stopPrice = o.TriggerPrice
		price = o.Price
		avgPrice = "" // GetAlgoOrderResp doesn't have AvgPrice
		timeInForce = o.TimeInForce
		orderID = o.AlgoId
		actualOrderId, _ = strconv.ParseUint(o.ActualOrderId, 10, 64)
		status = futures.OrderStatusType(o.AlgoStatus)
		executedQuantity = "0" // GetAlgoOrderResp doesn't have ExecutedQuantity
		time = o.CreateTime
		updateTime = o.UpdateTime
	default:
		return nil, fmt.Errorf("unsupported order source type: %T", orderSource)
	}

	// Use price or avgPrice
	orderPrice := price
	if orderPrice == "" {
		orderPrice = avgPrice
	}

	// Convert order type using type assertion
	var globalOrderType types.OrderType
	switch v := orderType.(type) {
	case futures.OrderType:
		globalOrderType = toGlobalFuturesOrderType(v)
	case futures.AlgoOrderType:
		globalOrderType = toGlobalFuturesOrderType(v)
	default:
		return nil, fmt.Errorf("unsupported order type: %T", orderType)
	}

	return &types.Order{
		SubmitOrder: types.SubmitOrder{
			ClientOrderID: clientOrderID,
			Symbol:        symbol,
			Side:          toGlobalFuturesSideType(side),
			Type:          globalOrderType,
			ReduceOnly:    reduceOnly,
			ClosePosition: closePosition,
			Quantity:      fixedpoint.MustNewFromString(origQuantity),
			StopPrice:     fixedpoint.MustNewFromString(stopPrice),
			Price:         fixedpoint.MustNewFromString(orderPrice),
			TimeInForce:   types.TimeInForce(timeInForce),
		},
		Exchange:         types.ExchangeBinance,
		OrderID:          uint64(orderID),
		ActualOrderId:    actualOrderId,
		Status:           toGlobalFuturesOrderStatus(status),
		ExecutedQuantity: fixedpoint.MustNewFromString(executedQuantity),
		CreationTime:     types.Time(millisecondTime(time)),
		UpdateTime:       types.Time(millisecondTime(updateTime)),
		IsFutures:        true,
		IsIsolated:       isIsolated,
	}, nil
}

func toGlobalFuturesTrade(t futures.AccountTrade, isIsolated bool) (*types.Trade, error) {
	// skip trade ID that is the same. however this should not happen
	var side types.SideType
	if t.Buyer {
		side = types.SideTypeBuy
	} else {
		side = types.SideTypeSell
	}

	price, err := fixedpoint.NewFromString(t.Price)
	if err != nil {
		return nil, errors.Wrapf(err, "price parse error, price: %+v", t.Price)
	}

	quantity, err := fixedpoint.NewFromString(t.Quantity)
	if err != nil {
		return nil, errors.Wrapf(err, "quantity parse error, quantity: %+v", t.Quantity)
	}

	var quoteQuantity fixedpoint.Value
	if len(t.QuoteQuantity) > 0 {
		quoteQuantity, err = fixedpoint.NewFromString(t.QuoteQuantity)
		if err != nil {
			return nil, errors.Wrapf(err, "quote quantity parse error, quoteQuantity: %+v", t.QuoteQuantity)
		}
	} else {
		quoteQuantity = price.Mul(quantity)
	}

	fee, err := fixedpoint.NewFromString(t.Commission)
	if err != nil {
		return nil, errors.Wrapf(err, "commission parse error, commission: %+v", t.Commission)
	}

	return &types.Trade{
		ID:            uint64(t.ID),
		OrderID:       uint64(t.OrderID),
		Price:         price,
		Symbol:        t.Symbol,
		Exchange:      "binance",
		Quantity:      quantity,
		QuoteQuantity: quoteQuantity,
		Side:          side,
		IsBuyer:       t.Buyer,
		IsMaker:       t.Maker,
		Fee:           fee,
		FeeCurrency:   t.CommissionAsset,
		Time:          types.Time(millisecondTime(t.Time)),
		IsFutures:     true,
		IsIsolated:    isIsolated,
	}, nil
}

func toGlobalFuturesSideType(side futures.SideType) types.SideType {
	switch side {
	case futures.SideTypeBuy:
		return types.SideTypeBuy

	case futures.SideTypeSell:
		return types.SideTypeSell

	default:
		log.Errorf("can not convert futures side type, unknown side type: %q", side)
		return ""
	}
}

// OrderTypeConstraint is a type constraint that limits to futures.OrderType or futures.AlgoOrderType
type OrderTypeConstraint interface {
	futures.OrderType | futures.AlgoOrderType
}

// toGlobalFuturesOrderType converts both futures.OrderType and futures.AlgoOrderType to types.OrderType
func toGlobalFuturesOrderType[T OrderTypeConstraint](orderType T) types.OrderType {
	orderTypeStr := string(orderType)

	switch orderTypeStr {
	// futures.OrderType values
	case string(futures.OrderTypeLimit):
		return types.OrderTypeLimit

	case string(futures.OrderTypeMarket):
		return types.OrderTypeMarket

	// futures.AlgoOrderType values
	case string(futures.AlgoOrderTypeStop):
		return types.OrderTypeStopLimit

	case string(futures.AlgoOrderTypeStopMarket):
		return types.OrderTypeStopMarket

	case string(futures.AlgoOrderTypeTakeProfit):
		return types.OrderTypeTakeProfit

	case string(futures.AlgoOrderTypeTakeProfitMarket):
		return types.OrderTypeTakeProfitMarket

	case string(futures.AlgoOrderTypeTrailingStopMarket):
		return types.OrderTypeStopMarket

	default:
		log.Errorf("unsupported binance futures order type: %s", orderTypeStr)
		return ""
	}
}

func toGlobalFuturesOrderStatus(orderStatus futures.OrderStatusType) types.OrderStatus {
	switch orderStatus {
	case futures.OrderStatusTypeNew:
		return types.OrderStatusNew

	case futures.OrderStatusTypeRejected:
		return types.OrderStatusRejected

	case futures.OrderStatusTypeCanceled:
		return types.OrderStatusCanceled

	case futures.OrderStatusTypePartiallyFilled:
		return types.OrderStatusPartiallyFilled

	case futures.OrderStatusTypeFilled:
		return types.OrderStatusFilled
	}

	return types.OrderStatus(orderStatus)
}

func toGlobalPositionRisk(positions []binanceapi.FuturesPositionRisk) []types.PositionRisk {
	retPositions := make([]types.PositionRisk, len(positions))
	for i, position := range positions {
		retPositions[i] = types.PositionRisk{
			LiquidationPrice:       position.LiquidationPrice,
			PositionSide:           toGlobalPositionSide(position.PositionSide),
			Exchange:               types.ExchangeBinance,
			Symbol:                 position.Symbol,
			MarkPrice:              position.MarkPrice,
			EntryPrice:             position.EntryPrice,
			PositionAmount:         position.PositionAmount,
			BreakEvenPrice:         position.BreakEvenPrice,
			UnrealizedPnL:          position.UnRealizedProfit,
			InitialMargin:          position.InitialMargin,
			Notional:               position.Notional,
			PositionInitialMargin:  position.PositionInitialMargin,
			MaintMargin:            position.MaintMargin,
			Adl:                    position.Adl,
			OpenOrderInitialMargin: position.OpenOrderInitialMargin,
			UpdateTime:             position.UpdateTime,
			MarginAsset:            position.MarginAsset,
		}
	}
	return retPositions
}

func toGlobalPositionSide(positionSide string) types.PositionType {
	switch positionSide {
	case "LONG":
		return types.PositionLong
	case "SHORT":
		return types.PositionShort
	default:
		return types.PositionType(positionSide)
	}
}

func toGlobalFuturesIncome(income binanceapi.FuturesIncome) types.FuturesIncome {
	return types.FuturesIncome{
		Exchange:   types.ExchangeBinance,
		Symbol:     income.Symbol,
		IncomeType: types.FuturesIncomeType(income.IncomeType),
		Income:     income.Income,
		Asset:      income.Asset,
		Info:       income.Info,
		Time:       income.Time.Time(),
		TxnID:      income.TranId,
		TradeID:    income.TradeId,
	}
}

func toGlobalFuturesFundingInfo(info binanceapi.FuturesFundingInfo) types.FuturesFundingInfo {
	var updateTime time.Time
	if info.UpdateTime != nil {
		updateTime = info.UpdateTime.Time()
	}

	return types.FuturesFundingInfo{
		Exchange:             types.ExchangeBinance,
		Symbol:               info.Symbol,
		FundingRateCap:       info.AdjustedFundingRateCap,
		FundingRateFloor:     info.AdjustedFundingRateFloor,
		FundingIntervalHours: info.FundingIntervalHours,
		UpdateTime:           updateTime,
	}
}

// toGlobalFuturesTakerBuySellVolume takes the symbol from the request, the response does not include it.
func toGlobalFuturesTakerBuySellVolume(
	symbol string, volume binanceapi.FuturesTakerBuySellVolume,
) types.FuturesTakerBuySellVolume {
	return types.FuturesTakerBuySellVolume{
		Exchange:     types.ExchangeBinance,
		Symbol:       symbol,
		BuySellRatio: volume.BuySellRatio,
		BuyVol:       volume.BuyVol,
		SellVol:      volume.SellVol,
		Time:         volume.Timestamp.Time(),
	}
}
