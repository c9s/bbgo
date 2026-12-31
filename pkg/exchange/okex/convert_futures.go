package okex

import (
	"fmt"
	"strconv"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/okex/okexapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

func toGlobalFuturesAccountInfo(account *okexapi.Account, positions []okexapi.Position) *types.FuturesAccount {
	return &types.FuturesAccount{
		Assets:                      toGlobalFuturesUserAssets(account.Details),
		Positions:                   toGlobalFuturesPositions(positions),
		TotalInitialMargin:          account.TotalInitialMargin,
		TotalMaintMargin:            account.TotalMaintMargin,
		TotalMarginBalance:          account.TotalEquityInUSD,
		TotalUnrealizedProfit:       account.UnrealizedPnl,
		TotalWalletBalance:          account.TotalEquityInUSD,
		TotalOpenOrderInitialMargin: account.TotalOpenOrderInitialMargin,
		AvailableBalance:            account.AvailableEquity,
	}
}

func toGlobalFuturesUserAssets(assets []okexapi.BalanceDetail) (retAssets types.FuturesAssetMap) {
	retFuturesAssets := make(types.FuturesAssetMap)
	for _, detail := range assets {
		retFuturesAssets[detail.Currency] = types.FuturesUserAsset{
			Asset:                  detail.Currency,
			InitialMargin:          fixedpoint.MustNewFromString(detail.Imr),
			MaintMargin:            fixedpoint.MustNewFromString(detail.Mmr),
			MarginBalance:          detail.EquityInUSD,
			MaxWithdrawAmount:      detail.Available,
			OpenOrderInitialMargin: fixedpoint.Zero,
			PositionInitialMargin:  fixedpoint.MustNewFromString(detail.Imr),
			UnrealizedProfit:       detail.UnrealizedProfitAndLoss,
			WalletBalance:          detail.EquityInUSD,
		}
	}
	return retFuturesAssets
}

func toGlobalFuturesPositions(futuresPositions []okexapi.Position) types.FuturesPositionMap {
	retFuturesPositions := make(types.FuturesPositionMap)
	for _, futuresPosition := range futuresPositions {
		isolated := futuresPosition.MgnMode == okexapi.MarginModeIsolated
		symbol := toGlobalSymbol(futuresPosition.InstId)
		positionSide := toGlobalPositionSide(okexapi.PosSide(futuresPosition.PosSide))

		posKey := types.NewPositionKey(symbol, positionSide)
		retFuturesPositions[posKey] = types.FuturesPosition{
			Isolated:     isolated,
			AverageCost:  futuresPosition.AvgPx,
			Base:         futuresPosition.Pos,
			Quote:        futuresPosition.Pos.Mul(futuresPosition.MarkPx),
			PositionSide: positionSide,
			PositionRisk: &toGlobalPositionRisk([]okexapi.Position{futuresPosition})[0],
			Symbol:       symbol,
		}
	}

	return retFuturesPositions
}

func toGlobalPositionSide(positionSide okexapi.PosSide) types.PositionType {
	switch positionSide {
	case okexapi.PosSideLong:
		return types.PositionLong
	case okexapi.PosSideShort:
		return types.PositionShort
	}
	return types.PositionType(positionSide)
}

func toGlobalPositionRisk(positions []okexapi.Position) []types.PositionRisk {
	retPositions := make([]types.PositionRisk, len(positions))
	for i, position := range positions {
		retPositions[i] = types.PositionRisk{
			Leverage:       position.Lever,
			Exchange:       types.ExchangeOKEx,
			Symbol:         toGlobalSymbol(position.InstId),
			PositionAmount: position.Pos,
			PositionSide:   toGlobalPositionSide(okexapi.PosSide(position.PosSide)),
			EntryPrice:     position.AvgPx,
			MarkPrice:      position.MarkPx,
			BreakEvenPrice: position.BePx,
			InitialMargin:  fixedpoint.MustNewFromString(position.Imr),
			MaintMargin:    fixedpoint.MustNewFromString(position.Mmr),
			UnrealizedPnL:  fixedpoint.MustNewFromString(position.Upl),
			Notional:       fixedpoint.MustNewFromString(position.NotionalUsd),
			MarginAsset:    position.Ccy,
			Adl:            position.Adl,
			UpdateTime:     position.UpdatedTime,
		}
	}
	return retPositions
}

// toGlobalFuturesIncome converts a funding fee bill.
// The payment is read from pnl as OKX documents, balChg only covers the account level balance.
func toGlobalFuturesIncome(bill okexapi.Bill) (types.FuturesIncome, error) {
	if bill.Type != okexapi.BillTypeFundingFee {
		return types.FuturesIncome{}, fmt.Errorf("unexpected bill type %q, bill id: %s", bill.Type, bill.BillId)
	}

	txnID, err := strconv.ParseInt(bill.BillId, 10, 64)
	if err != nil {
		return types.FuturesIncome{}, fmt.Errorf("failed to parse bill id %q: %w", bill.BillId, err)
	}

	return types.FuturesIncome{
		Exchange:   types.ExchangeOKEx,
		Symbol:     toGlobalSymbol(bill.InstrumentId),
		IncomeType: types.FuturesIncomeFundingFee,
		Income:     bill.Pnl,
		Asset:      bill.Currency,
		Info:       bill.Notes,
		Time:       bill.Timestamp.Time(),
		TxnID:      txnID,
		TradeID:    bill.TradeId,
	}, nil
}

// toGlobalPremiumIndex merges the funding rate and the mark price of the same instrument.
//
// Two OKX fields have misleading names:
//   - fundingTime is the upcoming settlement, nextFundingTime is the one after it
//   - fundingRate is the predicted rate of the upcoming settlement, which is what Binance reports as
//     lastFundingRate. settFundingRate is the rate that is already settled.
func toGlobalPremiumIndex(fundingRate okexapi.FundingRate, markPrice okexapi.MarkPrice) *types.PremiumIndex {
	return &types.PremiumIndex{
		Symbol:          toGlobalSymbol(fundingRate.InstrumentID),
		MarkPrice:       markPrice.MarkPrice,
		LastFundingRate: fundingRate.FundingRate,
		NextFundingTime: fundingRate.FundingTime.Time(),
		Time:            markPrice.Timestamp.Time(),
	}
}

// toGlobalFuturesFundingInfo derives the funding interval from the next two settlements, OKX has no field for it.
// An interval that is not a positive number of whole hours is an error, because callers divide by it.
func toGlobalFuturesFundingInfo(rate okexapi.FundingRate) (types.FuturesFundingInfo, error) {
	fundingTime, nextFundingTime := rate.FundingTime.Time(), rate.NextFundingTime.Time()
	if fundingTime.IsZero() || nextFundingTime.IsZero() {
		return types.FuturesFundingInfo{}, fmt.Errorf("missing funding time of %s", rate.InstrumentID)
	}

	interval := nextFundingTime.Sub(fundingTime)
	if interval <= 0 || interval%time.Hour != 0 {
		return types.FuturesFundingInfo{}, fmt.Errorf("unexpected funding interval of %s: %s", rate.InstrumentID, interval)
	}

	return types.FuturesFundingInfo{
		Exchange:             types.ExchangeOKEx,
		Symbol:               toGlobalSymbol(rate.InstrumentID),
		FundingRateCap:       rate.MaxFundingRate,
		FundingRateFloor:     rate.MinFundingRate,
		FundingIntervalHours: int(interval / time.Hour),
		UpdateTime:           rate.Timestamp.Time(),
	}, nil
}
