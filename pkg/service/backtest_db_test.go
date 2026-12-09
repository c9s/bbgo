package service

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/types"
)

type futuresKLineExchange struct {
	types.Exchange
	types.FuturesSettings
}

func TestTargetKlineTable_futuresSetting(t *testing.T) {
	ex := &futuresKLineExchange{Exchange: &fakeKLineExchange{}}
	assert.Equal(t, "binance_klines", targetKlineTable(ex))

	ex.UseFutures()
	assert.Equal(t, "binance_futures_klines", targetKlineTable(ex))
}
