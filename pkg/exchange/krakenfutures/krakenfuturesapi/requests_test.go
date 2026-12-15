package krakenfuturesapi

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

func TestGetInstrumentsRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/instruments", "instruments.json")

	resp, err := c.NewGetInstrumentsRequest().Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.Instruments, 4)

	btc := resp.Instruments[0]
	assert.Equal(t, "PF_XBTUSD", btc.Symbol)
	assert.Equal(t, "flexible_futures", btc.Type)
	assert.Equal(t, "BTC", btc.Base)
	assert.Equal(t, "USD", btc.Quote)
	assert.Equal(t, num("1"), btc.TickSize)
	assert.Equal(t, 4, btc.ContractValueTradePrecision)
	assert.True(t, btc.Tradeable)
	assert.Nil(t, btc.LastTradingTime, "a perpetual has no last trading time")
	assert.NotEmpty(t, btc.MarginLevels)
	assert.Equal(t, num("0.01"), btc.MarginLevels[0].InitialMargin)

	dated := resp.Instruments[2]
	assert.Equal(t, "FF_ETHUSD_261225", dated.Symbol)
	require.NotNil(t, dated.LastTradingTime)
	assert.Equal(t, time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC), dated.LastTradingTime.UTC())

	assert.Equal(t, -3, resp.Instruments[3].ContractValueTradePrecision, "PF_PEPEUSD sizes are multiples of 1000")
}

func TestGetTickersRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/tickers", "tickers.json")

	resp, err := c.NewGetTickersRequest().Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.Tickers, 3)

	var btc *Ticker
	for i := range resp.Tickers {
		if resp.Tickers[i].Symbol == "PF_XBTUSD" {
			btc = &resp.Tickers[i]
		}
	}
	require.NotNil(t, btc)
	assert.Equal(t, "perpetual", btc.Tag)
	assert.True(t, btc.Bid.Sign() > 0)
	assert.True(t, btc.Bid.Compare(btc.Ask) < 0)
	assert.True(t, btc.MarkPrice.Sign() > 0)
	assert.False(t, btc.FundingRate.IsZero())
}

func TestGetOrderBookRequest(t *testing.T) {
	c, captured := newMockClient(t, http.MethodGet, "/derivatives/api/v3/orderbook", "orderbook.json")

	resp, err := c.NewGetOrderBookRequest("PF_XBTUSD").Do(context.Background())
	require.NoError(t, err)

	req, _ := captured.get()
	assert.Equal(t, "PF_XBTUSD", req.URL.Query().Get("symbol"))

	// the live api sends both sides ascending: the best bid is the last one
	require.Len(t, resp.OrderBook.Bids, 3)
	assert.Equal(t, PriceLevel{Price: num("47932"), Size: num("0.6159")}, resp.OrderBook.Bids[2])
	assert.Equal(t, PriceLevel{Price: num("47933"), Size: num("0.0045")}, resp.OrderBook.Asks[0])
}

func TestGetCandlesRequest(t *testing.T) {
	c, captured := newMockClient(t, http.MethodGet, "/api/charts/v1/trade/PF_XBTUSD/1h", "candles.json")

	resp, err := c.NewGetCandlesRequest(TickTypeTrade, "PF_XBTUSD", Resolution1h).From(1797181200).Count(3).Do(context.Background())
	require.NoError(t, err)

	req, _ := captured.get()
	assert.Equal(t, "1797181200", req.URL.Query().Get("from"))
	assert.Equal(t, "3", req.URL.Query().Get("count"))

	require.Len(t, resp.Candles, 3)
	assert.Equal(t, time.UnixMilli(1797181200000).UTC(), resp.Candles[0].Time.Time())
	assert.Equal(t, num("47627"), resp.Candles[0].Open)
	assert.Equal(t, num("48142"), resp.Candles[1].High)
	assert.Equal(t, num("247.9519"), resp.Candles[0].Volume)
	assert.False(t, resp.MoreCandles)
}

func TestGetAccountsRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/accounts", "accounts.json")

	resp, err := c.NewGetAccountsRequest().Do(context.Background())
	require.NoError(t, err)

	require.NotNil(t, resp.Accounts.Cash)
	assert.Equal(t, num("141.31756797"), resp.Accounts.Cash.Balances["xbt"])

	require.NotNil(t, resp.Accounts.Flex)
	assert.NotEmpty(t, resp.Accounts.Flex.Currencies)
	assert.Contains(t, resp.Accounts.Margin, "fi_xbtusd", "the legacy wallets are kept raw")
}

func TestGetOpenPositionsRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/openpositions", "openpositions.json")

	resp, err := c.NewGetOpenPositionsRequest().Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.OpenPositions, 3)

	short := resp.OpenPositions[0]
	assert.Equal(t, "PF_XBTUSD", short.Symbol)
	assert.Equal(t, PositionSideShort, short.Side)
	assert.Equal(t, num("10000"), short.Size)
	assert.InDelta(t, 1.045432180096817e-05, short.UnrealizedFunding.Float64(), 1e-8, "exponent notation, within the 8 decimals of the default build")
	assert.True(t, resp.OpenPositions[1].UnrealizedFunding.IsZero(), "null")
	assert.Equal(t, num("5"), resp.OpenPositions[2].MaxFixedLeverage)
}

func TestSendOrderRequest(t *testing.T) {
	t.Run("placed", func(t *testing.T) {
		c, _ := newMockClient(t, http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder.json")
		resp, err := c.NewSendOrderRequest().OrderType(OrderTypeLimit).Symbol("PF_XBTUSD").Side(SideBuy).Size("1").Do(context.Background())
		require.NoError(t, err)
		assert.True(t, resp.SendStatus.Accepted())
		assert.Equal(t, "179f9af8-e45e-469d-b3e9-2fd4675cb7d0", resp.SendStatus.OrderID)
		require.NotEmpty(t, resp.SendStatus.OrderEvents)
		assert.Equal(t, "PLACE", resp.SendStatus.OrderEvents[0].Type)
		assert.Equal(t, "PF_XBTUSD", resp.SendStatus.OrderEvents[0].Order.Symbol)
	})

	t.Run("rejected", func(t *testing.T) {
		c, _ := newMockClient(t, http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder_rejected.json")
		resp, err := c.NewSendOrderRequest().OrderType(OrderTypePostOnly).Symbol("PF_XBTUSD").Side(SideBuy).Size("1").Do(context.Background())
		require.NoError(t, err, "a rejection is a successful response")
		assert.False(t, resp.SendStatus.Accepted())
		t.Logf("rejected status: %s", resp.SendStatus.Status)
	})

	t.Run("executed", func(t *testing.T) {
		c, _ := newMockClient(t, http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder_executed.json")
		resp, err := c.NewSendOrderRequest().OrderType(OrderTypeIOC).Symbol("PF_XBTUSD").Side(SideBuy).Size("1").Do(context.Background())
		require.NoError(t, err)
		assert.True(t, resp.SendStatus.Accepted())

		var execution *OrderEvent
		for i := range resp.SendStatus.OrderEvents {
			if resp.SendStatus.OrderEvents[i].Type == "EXECUTION" {
				execution = &resp.SendStatus.OrderEvents[i]
			}
		}
		require.NotNil(t, execution)
		assert.True(t, execution.Amount.Sign() > 0)
		assert.True(t, execution.Price.Sign() > 0)
		assert.NotEmpty(t, execution.ExecutionID)
	})
}

func TestCancelOrderRequest(t *testing.T) {
	c, captured := newMockClient(t, http.MethodPost, "/derivatives/api/v3/cancelorder", "cancelorder.json")

	resp, err := c.NewCancelOrderRequest().OrderID("cb4e34f6-4eb3-4d4b-9724-4c3035b99d47").Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, CancelStatusCancelled, resp.CancelStatus.Status)

	_, body := captured.get()
	assert.Equal(t, "order_id=cb4e34f6-4eb3-4d4b-9724-4c3035b99d47", body)
}

func TestCancelAllOrdersRequest(t *testing.T) {
	c, captured := newMockClient(t, http.MethodPost, "/derivatives/api/v3/cancelallorders", "cancelallorders.json")

	resp, err := c.NewCancelAllOrdersRequest().Symbol("PF_XBTUSD").Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "cancelled", resp.CancelStatus.Status)
	assert.NotEmpty(t, resp.CancelStatus.CancelledOrders)

	_, body := captured.get()
	assert.Equal(t, "symbol=PF_XBTUSD", body)
}

func TestGetOpenOrdersRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/openorders", "openorders.json")

	resp, err := c.NewGetOpenOrdersRequest().Do(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, resp.OpenOrders)

	o := resp.OpenOrders[0]
	assert.NotEmpty(t, o.OrderID)
	assert.NotEmpty(t, o.Symbol)
	assert.NotNil(t, o.ReceivedTime)
}

func TestGetOrdersStatusRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodPost, "/derivatives/api/v3/orders/status", "orders_status.json")

	resp, err := c.NewGetOrdersStatusRequest().CliOrdIDs([]string{"bbgo-test-1"}).Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.Orders, 2)

	o := resp.Orders[0]
	assert.Equal(t, OrderStatusEnteredBook, o.Status)
	assert.Equal(t, "bbgo-test-1", o.Order.CliOrdID)
	assert.Equal(t, num("0.0004"), o.Order.Filled)

	trigger := resp.Orders[1]
	assert.Equal(t, "TRIGGER_ORDER", trigger.Order.Type)
	require.NotNil(t, trigger.Order.PriceTriggerOptions)
	assert.Equal(t, num("41000"), trigger.Order.PriceTriggerOptions.TriggerPrice)
}

func TestGetFillsRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/fills", "fills.json")

	resp, err := c.NewGetFillsRequest().Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.Fills, 2)
	assert.Equal(t, "maker", resp.Fills[0].FillType)
	assert.Equal(t, num("5490"), resp.Fills[0].Size)
	assert.Equal(t, time.Date(2020, 7, 22, 13, 37, 27, 77000000, time.UTC), resp.Fills[0].FillTime.UTC())
}

func TestGetLeveragePreferencesRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/derivatives/api/v3/leveragepreferences", "leveragepreferences.json")

	resp, err := c.NewGetLeveragePreferencesRequest().Do(context.Background())
	require.NoError(t, err)
	require.NotEmpty(t, resp.LeveragePreferences)
	assert.NotEmpty(t, resp.LeveragePreferences[0].Symbol)
}

func TestSetLeveragePreferenceRequest(t *testing.T) {
	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	var body, method string
	transport := &httptesting.MockTransport{}
	transport.PUT("/derivatives/api/v3/leveragepreferences", func(req *http.Request) (*http.Response, error) {
		method = req.Method
		data, _ := io.ReadAll(req.Body)
		body = string(data)
		return httptesting.BuildResponseString(http.StatusOK, `{"result":"success","serverTime":"2026-12-13T19:44:18.438Z"}`), nil
	})
	c.HttpClient.Transport = transport

	_, err := c.NewSetLeveragePreferenceRequest("PF_XBTUSD").MaxLeverage("5").MarginMode(MarginModeCross).Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, method)
	assert.Equal(t, "marginMode=cross&maxLeverage=5&symbol=PF_XBTUSD", body)
}

func TestGetExecutionEventsRequest(t *testing.T) {
	c, _ := newMockClient(t, http.MethodGet, "/api/history/v3/executions", "history_executions.json")

	resp, err := c.NewGetExecutionEventsRequest().Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.Elements, 1)
	assert.NotEmpty(t, resp.ContinuationToken)

	e := resp.Elements[0].Event.Execution.Execution
	assert.Equal(t, "0e7d4a35-0c7b-4fc4-9b5e-6b0f3e3a9c11", e.UID)
	assert.Equal(t, "PF_XBTUSD", e.Order.Tradeable)
	assert.Equal(t, "Buy", e.Order.Direction)
	assert.Equal(t, "bbgo-test-2", e.Order.ClientID)
	assert.Equal(t, num("47950"), e.Price)
	assert.Equal(t, num("0.001"), e.Quantity)
	assert.Equal(t, num("0.023975"), e.OrderData.Fee)
	assert.Equal(t, "taker", e.ExecutionType)
	assert.Equal(t, time.UnixMilli(1797190000123).UTC(), e.Timestamp.Time())
}

func TestGetOrderEventsRequest(t *testing.T) {
	c, captured := newMockClient(t, http.MethodGet, "/api/history/v3/orders", "history_orders.json")

	resp, err := c.NewGetOrderEventsRequest().Tradeable("PF_XBTUSD").Closed(true).Do(context.Background())
	require.NoError(t, err)
	require.Len(t, resp.Elements, 2)

	req, _ := captured.get()
	assert.Equal(t, "closed=true&tradeable=PF_XBTUSD", req.URL.RawQuery)

	placed := resp.Elements[0].Event.OrderPlaced
	require.NotNil(t, placed)
	assert.Equal(t, "Post", placed.Order.OrderType)
	assert.Nil(t, resp.Elements[0].Event.OrderCancelled)

	cancelled := resp.Elements[1].Event.OrderCancelled
	require.NotNil(t, cancelled)
	assert.Equal(t, "5b3ce8a3-3a39-4c0a-9a74-6c4c8f2d0b21", cancelled.Order.UID)
	assert.Equal(t, "cancelled_by_user", cancelled.Reason)
}
