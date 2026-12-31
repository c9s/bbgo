package okex

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/exchange/okex/okexapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

var (
	_ types.ExchangeFuturesIncomeService = (*Exchange)(nil)
	_ types.ExchangeFundingFeeService    = (*Exchange)(nil)
)

func (e *Exchange) QueryFuturesAccount(ctx context.Context) (*types.Account, error) {
	accounts, err := e.queryAccountBalance(ctx)
	if err != nil {
		return nil, err
	}

	if len(accounts) == 0 {
		return nil, fmt.Errorf("account balance is empty")
	}

	positions, err := e.client.NewGetAccountPositionsRequest().
		InstType(okexapi.InstrumentTypeSwap).
		Do(ctx)
	if err != nil {
		return nil, err
	}

	balances := toGlobalBalance(&accounts[0])
	account := types.NewAccount()
	account.UpdateBalances(balances)
	account.AccountType = types.AccountTypeFutures
	account.FuturesInfo = toGlobalFuturesAccountInfo(&accounts[0], positions)

	return account, nil
}

func (e *Exchange) SetLeverage(ctx context.Context, symbol string, leverage int) error {
	if e.IsFutures {
		mgnMode := okexapi.MarginModeCross
		if e.IsIsolatedFutures {
			mgnMode = okexapi.MarginModeIsolated
		}

		_, err := e.client.NewSetAccountLeverageRequest().
			InstrumentId(toLocalSymbol(symbol, okexapi.InstrumentTypeSwap)).
			Leverage(leverage).
			MarginMode(okexapi.MarginMode(mgnMode)).
			Do(ctx)
		return err
	}
	return fmt.Errorf("not supported set leverage")
}

func (e *Exchange) QueryPositionRisk(ctx context.Context, symbol ...string) ([]types.PositionRisk, error) {
	var (
		positions []okexapi.Position
		err       error
	)

	if e.IsFutures {
		req := e.client.NewGetAccountPositionsRequest().
			InstType(okexapi.InstrumentTypeSwap)
		if len(symbol) > 0 {
			symbols := make([]string, len(symbol))
			for i, s := range symbol {
				symbols[i] = toLocalSymbol(s, okexapi.InstrumentTypeSwap)
			}
			req.InstId(strings.Join(symbols, ","))
		}
		if positions, err = req.Do(ctx); err != nil {
			return nil, err
		}
	}

	return toGlobalPositionRisk(positions), nil
}

// convertAdlRiskLevel maps the OKX position ADL indicator (1 ~ 5) to a risk level.
// ok is false for values outside 1 ~ 5, so that missing data is never reported as a real level.
func convertAdlRiskLevel(adl fixedpoint.Value) (level types.AdlRiskLevel, ok bool) {
	switch adl.Int() {
	case 1:
		return types.AdlRiskLevelLow, true
	case 2, 3:
		return types.AdlRiskLevelMiddle, true
	case 4:
		return types.AdlRiskLevelHigh, true
	case 5:
		return types.AdlRiskLevelExtremelyHigh, true
	}

	return "", false
}

func adlRiskLevelRank(level types.AdlRiskLevel) int {
	switch level {
	case types.AdlRiskLevelLow:
		return 1
	case types.AdlRiskLevelMiddle:
		return 2
	case types.AdlRiskLevelHigh:
		return 3
	case types.AdlRiskLevelExtremelyHigh:
		return 4
	}
	return 0
}

// QueryFuturesAdlRisk queries the ADL risk of the swap positions.
// An empty symbol queries all symbols. Symbols without an open position are absent from the result.
func (e *Exchange) QueryFuturesAdlRisk(ctx context.Context, symbol string) (map[string]*types.AdlRisk, error) {
	if !e.IsFutures {
		return nil, fmt.Errorf("not supported query ADL risk for non-futures exchange")
	}

	req := e.client.NewGetAccountPositionsRequest().
		InstType(okexapi.InstrumentTypeSwap)
	if symbol != "" {
		req.InstId(toLocalSymbol(symbol, okexapi.InstrumentTypeSwap))
	}

	positions, err := req.Do(ctx)
	if err != nil {
		return nil, err
	}

	adlRisks := make(map[string]*types.AdlRisk)
	for _, p := range positions {
		level, ok := convertAdlRiskLevel(p.Adl)
		if !ok {
			log.Warnf("unknown adl value %q for %s, skipped", p.Adl.String(), p.InstId)
			continue
		}

		updateTime := p.UpdatedTime.Time()
		if updateTime.IsZero() {
			updateTime = time.Now()
		}

		sym := toGlobalSymbol(p.InstId)
		// in long/short mode one instrument has several positions: keep the worst level
		if prev, found := adlRisks[sym]; found && adlRiskLevelRank(prev.RiskLevel) >= adlRiskLevelRank(level) {
			continue
		}

		adlRisks[sym] = &types.AdlRisk{
			Symbol:     sym,
			RiskLevel:  level,
			UpdateTime: updateTime,
		}
	}

	return adlRisks, nil
}

// QueryPremiumIndex queries the mark price and the funding rate of the upcoming settlement of a swap.
// OKX has no single endpoint for both, so two requests are sent.
func (e *Exchange) QueryPremiumIndex(ctx context.Context, symbol string) (*types.PremiumIndex, error) {
	if !e.IsFutures {
		return nil, fmt.Errorf("not supported query premium index for non-futures exchange")
	}

	instID := toLocalSymbol(symbol, okexapi.InstrumentTypeSwap)

	fundingRates, err := e.client.NewGetFundingRateRequest().InstrumentID(instID).Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query funding rate of %s: %w", instID, err)
	}

	if len(fundingRates) != 1 || fundingRates[0].InstrumentID != instID {
		return nil, fmt.Errorf("unexpected funding rate response of %s: %+v", instID, fundingRates)
	}

	markPrices, err := e.client.NewGetMarkPriceRequest().
		InstrumentType(okexapi.InstrumentTypeSwap).
		InstrumentID(instID).
		Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query mark price of %s: %w", instID, err)
	}

	if len(markPrices) != 1 || markPrices[0].InstrumentID != instID || markPrices[0].MarkPrice.Sign() <= 0 {
		return nil, fmt.Errorf("unexpected mark price response of %s: %+v", instID, markPrices)
	}

	return toGlobalPremiumIndex(fundingRates[0], markPrices[0]), nil
}

// QueryFuturesFundingInfo queries the funding interval and the funding rate limits of all swaps.
// Swaps without a valid funding interval are left out.
func (e *Exchange) QueryFuturesFundingInfo(ctx context.Context) ([]types.FuturesFundingInfo, error) {
	if !e.IsFutures {
		return nil, fmt.Errorf("not supported query futures funding info for non-futures exchange")
	}

	fundingRates, err := e.client.NewGetFundingRateRequest().InstrumentID(okexapi.InstrumentIDAny).Do(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query funding rates: %w", err)
	}

	infos := make([]types.FuturesFundingInfo, 0, len(fundingRates))
	for _, rate := range fundingRates {
		if rate.InstrumentType != okexapi.InstrumentTypeSwap {
			continue
		}

		info, err := toGlobalFuturesFundingInfo(rate)
		if err != nil {
			log.WithError(err).Warnf("invalid funding info of %s, skipped", rate.InstrumentID)
			continue
		}

		infos = append(infos, info)
	}

	// an empty result would look like a market without candidates
	if len(infos) == 0 {
		return nil, fmt.Errorf("no swap funding info found in %d funding rates", len(fundingRates))
	}

	return infos, nil
}

// TransferFuturesAccountAsset is a no-op: spot and swap trade from the same trading account on OKX,
// so an asset bought on spot is already available to the swap positions, and the other way around.
//
// Do not implement this with POST /api/v5/asset/transfer. It moves assets between the funding account
// and the trading account, so a transfer out would take the collateral away from the open positions.
//
// This only holds when the spot and the futures sessions use the same OKX account.
func (e *Exchange) TransferFuturesAccountAsset(
	ctx context.Context, asset string, amount fixedpoint.Value, io types.TransferDirection,
) error {
	switch io {
	case types.TransferIn, types.TransferOut:
		log.Debugf("no transfer needed for %s %s: spot and futures share the trading account", amount.String(), asset)
		return nil
	default:
		return fmt.Errorf("unexpected transfer direction: %d given", io)
	}
}

// QueryFuturesIncomeHistory queries the income history of the swap positions, the most recent first.
// Only types.FuturesIncomeFundingFee is supported. An empty symbol queries all symbols.
//
// OKX keeps the bills of the last 3 months, an earlier startTime is moved to that limit.
// All pages are read before returning, because OKX returns the most recent records first and callers
// like batch.FuturesIncomeBatchQuery move forward from the most recent record they receive.
func (e *Exchange) QueryFuturesIncomeHistory(
	ctx context.Context, symbol string, incomeType types.FuturesIncomeType, startTime, endTime *time.Time,
) ([]types.FuturesIncome, error) {
	if !e.IsFutures {
		return nil, fmt.Errorf("not supported query futures income history for non-futures exchange")
	}

	if incomeType != types.FuturesIncomeFundingFee {
		return nil, fmt.Errorf("unsupported futures income type: %q", incomeType)
	}

	req := e.client.NewGetAccountBillsArchiveRequest().
		InstrumentType(okexapi.InstrumentTypeSwap).
		BillType(okexapi.BillTypeFundingFee).
		Limit(defaultQueryLimit)

	if symbol != "" {
		req.InstrumentID(toLocalSymbol(symbol, okexapi.InstrumentTypeSwap))
	}

	if startTime != nil {
		since := *startTime
		if earliest := time.Now().Add(-maxHistoricalDataQueryPeriod); since.Before(earliest) {
			log.Warnf("futures income start time %s exceeds the 90 days limit, using %s", since, earliest)
			since = earliest
		}
		startTime = &since
		req.StartTime(since)
	}

	if endTime != nil {
		req.EndTime(*endTime)
	}

	var incomes []types.FuturesIncome
	var cursor string
	for {
		bills, err := req.Do(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query account bills: %w", err)
		}

		for _, bill := range bills {
			// OKX does not document whether begin and end are inclusive
			billTime := bill.Timestamp.Time()
			if (startTime != nil && billTime.Before(*startTime)) || (endTime != nil && billTime.After(*endTime)) {
				continue
			}

			income, err := toGlobalFuturesIncome(bill)
			if err != nil {
				return nil, err
			}

			incomes = append(incomes, income)
		}

		if len(bills) < defaultQueryLimit {
			return incomes, nil
		}

		nextCursor := bills[len(bills)-1].BillId
		if nextCursor == cursor {
			return nil, fmt.Errorf("account bills pagination does not advance, bill id: %q", cursor)
		}

		cursor = nextCursor
		req.After(cursor)
	}
}

func (e *Exchange) QueryFundingFeeHistory(
	ctx context.Context, symbol string, startTime, endTime *time.Time,
) ([]types.FundingFee, error) {
	incomes, err := e.QueryFuturesIncomeHistory(ctx, symbol, types.FuturesIncomeFundingFee, startTime, endTime)
	if err != nil {
		return nil, err
	}

	fees := make([]types.FundingFee, 0, len(incomes))
	for _, income := range incomes {
		fees = append(fees, types.FundingFee{
			Exchange: income.Exchange,
			Symbol:   income.Symbol,
			Asset:    income.Asset,
			Amount:   income.Income,
			Txn:      income.TxnID,
			Time:     income.Time,
		})
	}

	return fees, nil
}
