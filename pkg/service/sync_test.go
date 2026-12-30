package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex"
	"github.com/c9s/bbgo/pkg/service/bfxservice"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/types/mocks"
)

func TestSyncService_SyncBitfinexFundingTrades(t *testing.T) {
	ctx := context.Background()
	s := &SyncService{BitfinexFundingTradeService: &bfxservice.FundingTradeService{}}

	// skipped before the nil database is used
	other := mocks.NewMockExchange(gomock.NewController(t))
	other.EXPECT().Name().Return(types.ExchangeBinance)
	assert.NoError(t, s.SyncBitfinexFundingTrades(ctx, other, time.Now(), "fUST"))
	assert.NoError(t, s.SyncBitfinexFundingTrades(ctx, bitfinex.New("", ""), time.Now()))

	// the bitfinex session reaches the service
	err := s.SyncBitfinexFundingTrades(ctx, bitfinex.New("", ""), time.Now(), "tBTCUSD")
	assert.ErrorContains(t, err, "not a bitfinex funding symbol")
}
