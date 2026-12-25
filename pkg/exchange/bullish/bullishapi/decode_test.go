package bullishapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// The public fixtures were recorded from the live API on 2026-12-25; the private ones follow
// the field examples of the OpenAPI spec.

func decodeTestData(t *testing.T, name string, v any) {
	t.Helper()
	require.NoError(t, json.Unmarshal([]byte(readTestData(t, name)), v))
}

func TestDecode_Markets(t *testing.T) {
	var markets []Market
	decodeTestData(t, "markets.json", &markets)

	bySymbol := map[string]Market{}
	for _, m := range markets {
		bySymbol[m.Symbol] = m
	}

	btc := bySymbol["BTCUSDC"]
	assert.Equal(t, MarketTypeSpot, btc.MarketType)
	assert.Equal(t, "BTC", btc.BaseSymbol)
	assert.Equal(t, "USDC", btc.QuoteSymbol)
	// the precisions are strings on the wire
	assert.Equal(t, 4, btc.PricePrecision.Int())
	assert.Equal(t, 8, btc.QuantityPrecision.Int())
	assert.Equal(t, fixedpoint.MustNewFromString("0.1"), btc.TickSize)
	assert.Equal(t, fixedpoint.MustNewFromString("0.0001"), btc.MinQuantityLimit)
	assert.Equal(t, fixedpoint.MustNewFromString("100"), btc.MaxQuantityLimit)
	assert.True(t, btc.MarketEnabled)
	assert.True(t, btc.SpotTradingEnabled)
	assert.Contains(t, btc.OrderTypes, OrderTypeNamePostOnly)
	assert.Equal(t, int64(3), int64(btc.FeeGroupID), "a string on the wire")

	perp := bySymbol["BTC-USDC-PERP"]
	assert.Equal(t, MarketTypePerpetual, perp.MarketType)
	assert.Equal(t, "USDC", perp.SettlementAssetSymbol)

	var types []MarketType
	for _, m := range markets {
		types = append(types, m.MarketType)
	}
	assert.Contains(t, types, MarketTypeOption)
	assert.Contains(t, types, MarketTypeDatedFuture)

	var market Market
	decodeTestData(t, "market.json", &market)
	assert.Equal(t, "BTCUSDC", market.Symbol)
}

func TestDecode_Tick(t *testing.T) {
	var tick Tick
	decodeTestData(t, "tick.json", &tick)
	assert.Equal(t, "BTCUSDC", tick.Symbol)
	assert.Equal(t, fixedpoint.MustNewFromString("47760.2"), tick.BestBid)
	assert.Equal(t, fixedpoint.MustNewFromString("47760.3"), tick.BestAsk)
	assert.Equal(t, fixedpoint.MustNewFromString("50297.019"), tick.Last)
	assert.Equal(t, fixedpoint.MustNewFromString("15108.35277067"), tick.BaseVolume)
	assert.Equal(t, int64(1798192106689), tick.CreatedAtTimestamp.Time().UnixMilli())
}

func TestDecode_OrderBook(t *testing.T) {
	var book OrderBook
	decodeTestData(t, "orderbook.json", &book)
	assert.Equal(t, "BTCUSDC", book.Symbol)
	require.Len(t, book.Bids, 5)
	require.Len(t, book.Asks, 5)
	assert.Equal(t, fixedpoint.MustNewFromString("50297.1"), book.Bids[0].Price)
	assert.Equal(t, fixedpoint.MustNewFromString("0.00039036"), book.Bids[0].PriceLevelQuantity)
	assert.True(t, book.Bids[0].Price.Compare(book.Bids[1].Price) > 0, "bids descend")
	assert.True(t, book.Asks[0].Price.Compare(book.Asks[1].Price) < 0, "asks ascend")
	assert.Equal(t, int64(4234158945), book.SequenceNumber)
}

func TestDecode_MarketTrades(t *testing.T) {
	var trades []MarketTrade
	decodeTestData(t, "market_trades.json", &trades)
	require.Len(t, trades, 3)
	assert.Equal(t, "100140000131522122", trades[0].TradeID)
	assert.Equal(t, SideSell, trades[0].Side)
	assert.False(t, trades[0].IsTaker)
	assert.Equal(t, fixedpoint.MustNewFromString("0.00000133"), trades[0].Quantity)
	assert.Equal(t, int64(1798192107688), trades[0].CreatedAtTimestamp.Time().UnixMilli())
}

func TestDecode_Candles(t *testing.T) {
	var page CandlePage
	decodeTestData(t, "candles.json", &page)
	require.Len(t, page.Data, 3)
	c := page.Data[0]
	assert.Equal(t, fixedpoint.MustNewFromString("50317.5249"), c.Open)
	assert.Equal(t, fixedpoint.MustNewFromString("50341.3622"), c.High)
	assert.Equal(t, fixedpoint.MustNewFromString("50240.4473"), c.Low)
	assert.Equal(t, fixedpoint.MustNewFromString("50323.98"), c.Close)
	assert.Equal(t, fixedpoint.MustNewFromString("19.94612212"), c.Volume)
	assert.Equal(t, int64(1798192020000), c.CreatedAtTimestamp.Time().UnixMilli())
	assert.Equal(t, "MjAyNi0xMi0yNVQwODowODowMC4wMDBa", page.Links.NextPage())
	assert.Equal(t, "", page.Links.PreviousPage())
}

func TestDecode_Time(t *testing.T) {
	// the timestamp is a number here, a string everywhere else
	var st ServerTime
	decodeTestData(t, "time.json", &st)
	assert.Equal(t, int64(1798192107867), st.Timestamp.Time().UnixMilli())
}

func TestDecode_Orders(t *testing.T) {
	var page OrderPage
	decodeTestData(t, "orders_page.json", &page)
	require.Len(t, page.Data, 2)

	open := page.Data[0]
	assert.Equal(t, "797735387747975680", open.OrderID)
	assert.Equal(t, "1798190000000001", open.ClientOrderID)
	assert.Equal(t, OrderTypeNameLimit, open.Type)
	assert.Equal(t, OrderStatusOpen, open.Status)
	assert.Equal(t, ReasonCode("6001"), open.StatusReasonCode)
	assert.Equal(t, fixedpoint.MustNewFromString("0.005"), open.QuantityFilled)
	assert.Equal(t, fixedpoint.MustNewFromString("50120.5"), open.AverageFillPrice)
	assert.True(t, open.StopPrice.IsZero(), "a null stop price")

	cancelled := page.Data[1]
	assert.Equal(t, OrderStatusCancelled, cancelled.Status)
	assert.Equal(t, OrderTypeNamePostOnly, cancelled.Type)
	assert.Equal(t, "", cancelled.ClientOrderID)
	assert.True(t, cancelled.AverageFillPrice.IsZero())

	assert.Equal(t, "Mjk3NzM1MzQ5NDI0NjIwMDMy", page.Links.NextPage())
}

// TestDecode_WebSocketOrder decodes the order payload of the private WebSocket as documented,
// which uses the older field names and a numeric status reason code.
func TestDecode_WebSocketOrder(t *testing.T) {
	var o Order
	require.NoError(t, json.Unmarshal([]byte(`{
		"handle": "1798190000000001", "orderId": "392883006043848705", "symbol": "BTCUSD",
		"price": "66858.2000", "averageFillPrice": "66858.2000", "stopPrice": null, "margin": true,
		"quantity": "2.00000000", "quantityFilled": "2.00000000", "quoteAmount": "23000.0000",
		"baseFee": "0.00000000", "quoteFee": "0.0005", "side": "BUY", "isLiquidation": false,
		"type": "LMT", "timeInForce": "GTC", "status": "CLOSED", "statusReason": "Executed",
		"statusReasonCode": 6002, "createdAtTimestamp": "1640849795918"}`), &o))

	assert.Equal(t, "1798190000000001", o.ClientOrderID)
	assert.True(t, o.AllowBorrow)
	assert.Equal(t, ReasonCode("6002"), o.StatusReasonCode)
	assert.Equal(t, OrderStatusClosed, o.Status)

	var tr Trade
	require.NoError(t, json.Unmarshal([]byte(`{"tradeId": "100014000000000118", "orderId": "392883006043848705",
		"handle": "123456", "symbol": "BTCUSD", "price": "66858.2000", "quantity": "2.00000000"}`), &tr))
	assert.Equal(t, "123456", tr.ClientOrderID)
}

func TestDecode_Trades(t *testing.T) {
	var page TradePage
	decodeTestData(t, "trades_page.json", &page)
	require.Len(t, page.Data, 1)
	tr := page.Data[0]
	assert.Equal(t, "100140000131522122", tr.TradeID)
	assert.Equal(t, "797735387747975680", tr.OrderID)
	assert.Equal(t, SideBuy, tr.Side)
	assert.Equal(t, fixedpoint.MustNewFromString("0.0501"), tr.QuoteFee)
	assert.Equal(t, "USDC", tr.TradeRebateAssetSymbol)
	assert.Equal(t, "", page.Links.NextPage())
}
