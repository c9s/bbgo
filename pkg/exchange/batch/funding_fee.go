package batch

import (
	"context"
	"fmt"
	"time"

	"golang.org/x/time/rate"

	"github.com/c9s/bbgo/pkg/types"
)

// FuturesIncomeHistoryService is the futures income history query used by FuturesIncomeBatchQuery
type FuturesIncomeHistoryService = types.ExchangeFuturesIncomeService

type FuturesIncomeBatchQuery struct {
	FuturesIncomeHistoryService
}

func (e *FuturesIncomeBatchQuery) Query(ctx context.Context, symbol string, incomeType types.FuturesIncomeType, startTime, endTime time.Time) (c chan types.FuturesIncome, errC chan error) {
	query := &AsyncTimeRangedBatchQuery{
		Type:        types.FuturesIncome{},
		Limiter:     rate.NewLimiter(rate.Every(3*time.Second), 1),
		JumpIfEmpty: time.Hour * 24 * 30,
		Q: func(startTime, endTime time.Time) (interface{}, error) {
			return e.QueryFuturesIncomeHistory(ctx, symbol, incomeType, &startTime, &endTime)
		},
		T: func(obj interface{}) time.Time {
			return obj.(types.FuturesIncome).Time
		},
		ID: func(obj interface{}) string {
			income := obj.(types.FuturesIncome)
			return income.Time.String()
		},
	}

	c = make(chan types.FuturesIncome, 100)
	errC = query.Query(ctx, c, startTime, endTime)
	return c, errC
}

type FuturesFundingFeeBatchQuery struct {
	types.ExchangeFundingFeeService
}

func (e *FuturesFundingFeeBatchQuery) Query(ctx context.Context, symbol string, startTime, endTime time.Time) (c chan types.FundingFee, errC chan error) {
	query := &AsyncTimeRangedBatchQuery{
		Type:        types.FundingFee{},
		Limiter:     rate.NewLimiter(rate.Every(3*time.Second), 1),
		JumpIfEmpty: time.Hour * 24 * 30,
		Q: func(startTime_, endTime_ time.Time) (interface{}, error) {
			return e.ExchangeFundingFeeService.QueryFundingFeeHistory(ctx, symbol, &startTime_, &endTime_)
		},
		T: func(obj interface{}) time.Time {
			return obj.(types.FundingFee).Time
		},
		ID: func(obj interface{}) string {
			fee := obj.(types.FundingFee)
			return fmt.Sprintf("%s-%s-%d", fee.Exchange, fee.Symbol, fee.Txn)
		},
	}
	c = make(chan types.FundingFee, 100)
	errC = query.Query(ctx, c, startTime, endTime)
	return c, errC
}
