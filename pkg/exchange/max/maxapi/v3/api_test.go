package v3

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file replay recordings of the MAX staging site; see
// newRecordedClient for how to record them again.

const testMarket = "btcusdt"

func TestPublicAPI(t *testing.T) {
	client, _ := newRecordedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	t.Run("GetTimestampRequest", func(t *testing.T) {
		resp, err := client.NewGetTimestampRequest().Do(ctx)
		require.NoError(t, err)
		assert.NotZero(t, resp.TimestampInSeconds)
	})

	t.Run("GetMarketsRequest", func(t *testing.T) {
		markets, err := client.NewGetMarketsRequest().Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, markets)

		found := false
		for _, m := range markets {
			assert.NotEmpty(t, m.ID)
			if m.ID == testMarket {
				found = true
			}
		}
		assert.True(t, found, "market %s not found", testMarket)
	})

	t.Run("GetCurrenciesRequest", func(t *testing.T) {
		currencies, err := client.NewGetCurrenciesRequest().Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, currencies)
		for _, c := range currencies {
			assert.NotEmpty(t, c.Currency)
			assert.Contains(t, []string{"fiat", "crypto"}, c.Type)
			for _, n := range c.Networks {
				assert.NotEmpty(t, n.ID)
				assert.NotEmpty(t, n.NetworkProtocol)
			}
		}
	})

	t.Run("GetTickerRequest", func(t *testing.T) {
		ticker, err := client.NewGetTickerRequest().Market(testMarket).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, testMarket, ticker.Market)
	})

	t.Run("GetTickersRequest", func(t *testing.T) {
		tickers, err := client.NewGetTickersRequest().Markets([]string{testMarket, "ethusdt"}).Do(ctx)
		require.NoError(t, err)
		assert.Len(t, tickers, 2)
	})

	t.Run("GetDepthRequest", func(t *testing.T) {
		depth, err := client.NewGetDepthRequest().Market(testMarket).Limit(5).Do(ctx)
		require.NoError(t, err)
		assert.NotZero(t, depth.Timestamp)
	})

	t.Run("GetKLinesRequest", func(t *testing.T) {
		klines, err := client.NewGetKLinesRequest().Market(testMarket).Period(60).Limit(3).Do(ctx)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(klines), 3)
		for _, k := range klines {
			assert.Len(t, k, 6) // timestamp, open, high, low, close, volume
		}
	})

	t.Run("GetPublicTradesRequest", func(t *testing.T) {
		trades, err := client.NewGetPublicTradesRequest(testMarket).Limit(5).Do(ctx)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(trades), 5)
		for _, trade := range trades {
			assert.NotZero(t, trade.ID)
			assert.Equal(t, testMarket, trade.Market)
			assert.True(t, trade.Price.Sign() > 0)
			assert.Contains(t, []string{"bid", "ask"}, trade.Side)
		}
	})
}

func TestAccountAPI(t *testing.T) {
	client, _ := newRecordedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	t.Run("GetUserInfoRequest", func(t *testing.T) {
		info, err := client.NewGetUserInfoRequest().Do(ctx)
		require.NoError(t, err)
		assert.NotEmpty(t, info.Email)
	})

	t.Run("GetWalletAccountsRequest", func(t *testing.T) {
		accounts, err := client.NewGetWalletAccountsRequest(WalletTypeSpot).Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, accounts)
		for _, a := range accounts {
			assert.NotEmpty(t, a.Currency)
		}
	})

	t.Run("GetWalletOpenOrdersRequest", func(t *testing.T) {
		// market is optional: without it the open orders of every market are returned
		_, err := client.NewGetWalletOpenOrdersRequest(WalletTypeSpot).Limit(10).Do(ctx)
		require.NoError(t, err)
	})

	t.Run("GetWalletClosedOrdersRequest", func(t *testing.T) {
		orders, err := client.NewGetWalletClosedOrdersRequest(WalletTypeSpot).Market(testMarket).Limit(10).Do(ctx)
		require.NoError(t, err)
		for _, o := range orders {
			assert.Equal(t, testMarket, o.Market)
		}
	})

	t.Run("GetWalletOrderHistoryRequest", func(t *testing.T) {
		orders, err := client.NewGetWalletOrderHistoryRequest(WalletTypeSpot).Market(testMarket).FromID(1).Limit(10).Do(ctx)
		require.NoError(t, err)
		for _, o := range orders {
			assert.Equal(t, testMarket, o.Market)
		}
	})

	t.Run("GetWalletTradesRequest", func(t *testing.T) {
		trades, err := client.NewGetWalletTradesRequest(WalletTypeSpot).Market(testMarket).Limit(10).Do(ctx)
		require.NoError(t, err)
		for _, trade := range trades {
			assert.Equal(t, testMarket, trade.Market)
		}
	})

	t.Run("GetRewardsRequest", func(t *testing.T) {
		_, err := client.NewGetRewardsRequest().Limit(10).Do(ctx)
		require.NoError(t, err)
	})
}

func TestFundingAPI(t *testing.T) {
	client, _ := newRecordedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	t.Run("Deposits", func(t *testing.T) {
		deposits, err := client.NewGetDepositHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		if len(deposits) == 0 {
			t.Skip("no deposits to query")
		}

		deposit, err := client.NewGetDepositRequest().Uuid(deposits[0].UUID).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, deposits[0].UUID, deposit.UUID)
		assert.Equal(t, deposits[0].Currency, deposit.Currency)
	})

	t.Run("GetDepositAddressRequest", func(t *testing.T) {
		address, err := client.NewGetDepositAddressRequest("trc20usdt").Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, "usdt", address.Currency)
		assert.Equal(t, "trc20usdt", address.CurrencyVersion)
	})

	t.Run("Withdrawals", func(t *testing.T) {
		withdrawals, err := client.NewGetWithdrawalHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		if len(withdrawals) == 0 {
			t.Skip("no withdrawals to query")
		}

		withdrawal, err := client.NewGetWithdrawalRequest(withdrawals[0].UUID).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, withdrawals[0].UUID, withdrawal.UUID)
	})

	t.Run("GetWithdrawalAddressesRequest", func(t *testing.T) {
		addresses, err := client.NewGetWithdrawalAddressesRequest().Currency("usdt").Do(ctx)
		require.NoError(t, err)
		for _, a := range addresses {
			assert.Equal(t, "usdt", a.Currency)
		}
	})

	t.Run("GetInternalTransferHistoryRequest", func(t *testing.T) {
		transfers, err := client.NewGetInternalTransferHistoryRequest(InternalTransferSideIn).Limit(5).Do(ctx)
		require.NoError(t, err)
		for _, transfer := range transfers {
			assert.NotEmpty(t, transfer.UUID)
		}
	})

	t.Run("FundDeposits", func(t *testing.T) {
		records, err := client.NewGetFundDepositHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		if len(records) == 0 {
			t.Skip("no fund deposits to query")
		}

		record, err := client.NewGetFundDepositRequest(records[0].SN).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, records[0].SN, record.SN)
	})

	t.Run("FundWithdrawals", func(t *testing.T) {
		records, err := client.NewGetFundWithdrawalHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		if len(records) == 0 {
			t.Skip("no fund withdrawals to query")
		}

		record, err := client.NewGetFundWithdrawalRequest(records[0].SN).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, records[0].SN, record.SN)
	})

	t.Run("FundTransfers", func(t *testing.T) {
		records, err := client.NewGetFundTransferHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		if len(records) == 0 {
			t.Skip("no fund transfers to query")
		}

		record, err := client.NewGetFundTransferRequest(records[0].SN).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, records[0].SN, record.SN)
	})

	t.Run("FundRewards", func(t *testing.T) {
		records, err := client.NewGetFundRewardHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		if len(records) == 0 {
			t.Skip("no fund rewards to query")
		}

		record, err := client.NewGetFundRewardRequest(records[0].SN).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, records[0].SN, record.SN)
	})
}

// testOrderParams returns a buy limit order far below the market, sized at the
// market minimum, so that it rests on the book without filling.
func testOrderParams(t *testing.T, ctx context.Context, client *Client) (price, volume string) {
	markets, err := client.NewGetMarketsRequest().Do(ctx)
	require.NoError(t, err)

	var market *Market
	for i := range markets {
		if markets[i].ID == testMarket {
			market = &markets[i]
		}
	}
	require.NotNil(t, market, "market %s not found", testMarket)

	ticker, err := client.NewGetTickerRequest().Market(testMarket).Do(ctx)
	require.NoError(t, err)

	p := ticker.Buy.Mul(fixedpoint.NewFromFloat(0.7)).Round(market.QuoteUnitPrecision, fixedpoint.Down)
	v := market.MinQuoteAmount.Div(p).Round(market.BaseUnitPrecision, fixedpoint.Up)
	if v.Compare(market.MinBaseAmount) < 0 {
		v = market.MinBaseAmount
	}

	// pad above the minimum notional, which is checked after rounding
	v = v.Add(fixedpoint.NewFromFloat(math.Pow10(-market.BaseUnitPrecision)))
	return p.FormatString(market.QuoteUnitPrecision), v.FormatString(market.BaseUnitPrecision)
}

func TestOrderAPI(t *testing.T) {
	client, _ := newRecordedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	price, volume := testOrderParams(t, ctx, client)
	// MAX rejects a reused client order id, so make one per recording; on
	// replay the recorded id comes back, hence the prefix check below.
	clientOrderID := fmt.Sprintf("bbgo-test-%d", time.Now().UnixNano())

	order, err := client.NewCreateWalletOrderRequest(WalletTypeSpot).
		Market(testMarket).
		Side("buy").
		OrderType(OrderTypeLimit).
		Price(price).
		Volume(volume).
		ClientOrderID(clientOrderID).
		Do(ctx)
	require.NoError(t, err)
	require.NotNil(t, order)
	assert.Equal(t, testMarket, order.Market)
	assert.Equal(t, OrderTypeLimit, order.OrderType)
	assert.True(t, strings.HasPrefix(order.ClientOID, "bbgo-test-"), "client oid %q", order.ClientOID)

	t.Run("GetOrderRequest", func(t *testing.T) {
		got, err := client.NewGetOrderRequest().Id(order.ID).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, order.ID, got.ID)
		assert.Equal(t, order.ClientOID, got.ClientOID)
	})

	t.Run("GetOrderTradesRequest", func(t *testing.T) {
		trades, err := client.NewGetOrderTradesRequest().OrderID(order.ID).Do(ctx)
		require.NoError(t, err)
		assert.Empty(t, trades, "the test order should not fill")
	})

	t.Run("CancelOrderRequest", func(t *testing.T) {
		// the server answers {"success":true}, so the returned Order is empty
		_, err := client.NewCancelOrderRequest().Id(order.ID).Do(ctx)
		require.NoError(t, err)
	})
}

func TestCancelWalletOrderAllAPI(t *testing.T) {
	client, _ := newRecordedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	price, volume := testOrderParams(t, ctx, client)

	order, err := client.NewCreateWalletOrderRequest(WalletTypeSpot).
		Market(testMarket).
		Side("buy").
		OrderType(OrderTypePostOnly).
		Price(price).
		Volume(volume).
		Do(ctx)
	require.NoError(t, err)

	responses, err := client.NewCancelWalletOrderAllRequest(WalletTypeSpot).Market(testMarket).Do(ctx)
	require.NoError(t, err)

	found := false
	for _, resp := range responses {
		assert.Nil(t, resp.Error)
		if resp.Order.ID == order.ID {
			found = true
		}
	}
	assert.True(t, found, "order %d was not canceled", order.ID)
}

func TestConvertAPI(t *testing.T) {
	client, _ := newRecordedClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	converted, err := client.NewCreateConvertRequest("usdt", "btc").FromAmount("20").Do(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, converted.SN)
	assert.Equal(t, "usdt", converted.FromCurrency)
	assert.Equal(t, "btc", converted.ToCurrency)
	assert.Equal(t, fixedpoint.NewFromInt(20), converted.FromAmount)
	assert.Equal(t, "btc", converted.FeeCurrency)
	assert.True(t, converted.ToAmount.Sign() > 0)
	assert.False(t, converted.CreatedAt.Time().IsZero())

	t.Run("GetConvertRequest", func(t *testing.T) {
		got, err := client.NewGetConvertRequest(converted.SN).Do(ctx)
		require.NoError(t, err)
		assert.Equal(t, converted.SN, got.SN)
		assert.Equal(t, converted.ToAmount, got.ToAmount)
	})

	t.Run("GetConvertHistoryRequest", func(t *testing.T) {
		history, err := client.NewGetConvertHistoryRequest().Limit(5).Do(ctx)
		require.NoError(t, err)
		require.NotEmpty(t, history)
		assert.Equal(t, converted.SN, history[0].SN, "history is newest first")
	})
}
