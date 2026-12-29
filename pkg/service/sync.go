package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	bbgoEx "github.com/c9s/bbgo/pkg/exchange"
	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/cache"
	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/service/bfxservice"
	"github.com/c9s/bbgo/pkg/types"
	"github.com/c9s/bbgo/pkg/util"
)

var ErrNotImplemented = errors.New("not implemented")
var ErrExchangeRewardServiceNotImplemented = errors.New("exchange does not implement ExchangeRewardService interface")

type SyncService struct {
	TradeService    *TradeService
	OrderService    *OrderService
	RewardService   *RewardService
	WithdrawService *WithdrawService
	DepositService  *DepositService
	MarginService   *MarginService
	FuturesService  *FuturesService

	// MarginInterestValuationService, when set, values the synced margin interests in USDT
	MarginInterestValuationService *MarginInterestValuationService

	BitfinexFundingTradeService *bfxservice.FundingTradeService
}

// SyncSessionSymbols syncs the trades from the given exchange session
func (s *SyncService) SyncSessionSymbols(
	ctx context.Context, exchange types.Exchange,
	startTime, endTime time.Time,
	symbols ...string,
) error {
	markets, err := cache.LoadExchangeMarketsWithCache(ctx, exchange)
	if err != nil {
		return err
	}

	logger := log.WithFields(log.Fields{"service": "sync", "exchange": exchange.Name(), "uuid": uuid.New().String()})
	ctx = util.SetLoggerToCtx(ctx, logger)
	for _, symbol := range symbols {
		// skip symbols do not exist in the market info
		if _, ok := markets[symbol]; !ok {
			continue
		}

		logger.Infof("syncing %s %s trades from %s to %s ...", exchange.Name(), symbol, startTime, endTime)
		if err := s.TradeService.Sync(ctx, exchange, symbol, startTime, endTime); err != nil {
			return err
		}

		logger.Infof("syncing %s %s orders from %s to %s...", exchange.Name(), symbol, startTime, endTime)
		if err := s.OrderService.Sync(ctx, exchange, symbol, startTime, endTime); err != nil {
			return err
		}

		_, isFutures, _, _ := bbgoEx.GetSessionAttributes(exchange)
		if isFutures {
			if service, ok := exchange.(ExchangeFuturesService); ok {
				logger.Infof("syncing %s %s futures data...", exchange.Name(), symbol)
				if err := s.FuturesService.Sync(ctx, service, symbol, startTime, endTime); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

func (s *SyncService) SyncMarginHistory(
	ctx context.Context, exchange types.Exchange, sessionName string, startTime time.Time, assets ...string,
) error {
	if _, implemented := exchange.(types.MarginHistoryService); !implemented {
		log.Debugf("exchange %T does not support types.MarginHistoryService", exchange)
		return nil
	}

	if marginExchange, implemented := exchange.(types.MarginExchange); !implemented {
		log.Debugf("exchange %T does not implement types.MarginExchange", exchange)
		return nil
	} else {
		marginSettings := marginExchange.GetMarginSettings()
		if !marginSettings.IsMargin {
			log.Debugf("exchange %T is not using margin", exchange)
			return nil
		}
	}

	log.Infof("syncing %s margin history: %v...", exchange.Name(), assets)
	for _, asset := range assets {
		if err := s.MarginService.Sync(ctx, exchange, sessionName, asset, startTime); err != nil {
			return err
		}
	}

	if err := s.syncMarginFeeAssetInterests(ctx, exchange, sessionName, startTime, assets); err != nil {
		return err
	}

	// a row that cannot be priced now is stored unpriced and priced by a later
	// sync, so a kline or market failure does not stop the startup sync
	if s.MarginInterestValuationService != nil {
		if err := s.MarginInterestValuationService.Sync(ctx, exchange, sessionName, startTime); err != nil {
			log.WithError(err).Warnf("unable to value the %s margin interests of session %q", exchange.Name(), sessionName)
		}
	}

	return nil
}

// syncMarginFeeAssetInterests syncs the interests of the fee asset (BNB on
// Binance) when it is not one of assets: interest paid with BNB deduction is
// stored under it, so without it the listed assets would miss those rows.
// Only the interests are synced, not the loans and repays of the fee asset.
func (s *SyncService) syncMarginFeeAssetInterests(
	ctx context.Context, exchange types.Exchange, sessionName string, startTime time.Time, assets []string,
) error {
	fee := MarginInterestFeeAsset(exchange.Name())
	if fee == "" || slices.Contains(assets, fee) {
		log.Warnf(
			"[MarginService] fee asset %q is not included in interest payments for exchange session %s, margin assets: %v",
			fee, sessionName, assets,
		)
		return nil
	}

	if err := ValidateMarginSessionName(sessionName); err != nil {
		return fmt.Errorf("invalid margin session name: %w", err)
	}

	log.Infof("[MarginService] syncing %s margin interests paid in %s...", exchange.Name(), fee)
	return s.MarginService.SyncInterests(ctx, exchange, sessionName, fee, startTime)
}

// SyncBitfinexFundingTrades syncs the public funding trades of the funding symbols (e.g. fUST),
// and does nothing if exchange is not Bitfinex. The trades are market data: they don't depend
// on the account, so the wallets of the session are not checked.
func (s *SyncService) SyncBitfinexFundingTrades(
	ctx context.Context, exchange types.Exchange, startTime time.Time, symbols ...string,
) error {
	if exchange.Name() != types.ExchangeBitfinex || len(symbols) == 0 {
		return nil
	}

	provider, ok := exchange.(interface{ GetApiClient() *bfxapi.Client })
	if !ok {
		return fmt.Errorf("exchange %T does not provide the bitfinex api client", exchange)
	}

	for _, symbol := range symbols {
		log.Infof("syncing %s %s public funding trades since %s...", exchange.Name(), symbol, startTime)
		n, err := s.BitfinexFundingTradeService.Sync(ctx, provider.GetApiClient(), symbol, startTime)
		if err != nil {
			return err
		}

		log.Infof("synced %d %s %s public funding trades", n, exchange.Name(), symbol)
	}

	return nil
}

func (s *SyncService) SyncRewardHistory(ctx context.Context, exchange types.Exchange, startTime time.Time) error {
	if _, implemented := exchange.(types.ExchangeRewardService); !implemented {
		return nil
	}

	log.Infof("syncing %s reward records...", exchange.Name())
	if util.IsPaperTrade() {
		log.Info("reward is not supported in paper trading")
		return nil
	}
	if err := s.RewardService.Sync(ctx, exchange, startTime); err != nil {
		return err
	}

	return nil
}

func (s *SyncService) SyncDepositHistory(ctx context.Context, exchange types.Exchange, startTime time.Time) error {
	log.Infof("syncing %s deposit records...", exchange.Name())
	if util.IsPaperTrade() {
		log.Info("deposit is not supported in paper trading")
		return nil
	}

	if err := s.DepositService.Sync(ctx, exchange, startTime); err != nil {
		if err != ErrNotImplemented {
			log.Warnf("%s deposit service is not supported", exchange.Name())
			return err
		}
	}

	return nil
}

func (s *SyncService) SyncWithdrawHistory(ctx context.Context, exchange types.Exchange, startTime time.Time) error {
	log.Infof("syncing %s withdraw records...", exchange.Name())
	if util.IsPaperTrade() {
		log.Info("withdraw is not supported in paper trading")
		return nil
	}

	if err := s.WithdrawService.Sync(ctx, exchange, startTime); err != nil {
		if err != ErrNotImplemented {
			log.Warnf("%s withdraw service is not supported", exchange.Name())
			return err
		}
	}

	return nil
}
