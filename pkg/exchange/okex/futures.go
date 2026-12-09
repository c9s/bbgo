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
