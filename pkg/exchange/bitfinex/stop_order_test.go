package bitfinex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	. "github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

const stopOrderTestSymbol = "BTCUSDT"

func TestExchange_SubmitOrder_Prices(t *testing.T) {
	for _, tc := range []struct {
		orderType        types.OrderType
		price, stopPrice string
		sentType         bfxapi.OrderType
		sentPrice        any // nil if the parameter must not be sent
		sentAuxLimit     any
	}{
		{types.OrderTypeStopLimit, "89000", "90000", bfxapi.OrderTypeExchangeStopLimit, "90000", "89000"},
		{types.OrderTypeStopMarket, "0", "90000", bfxapi.OrderTypeExchangeStop, "90000", nil},
		// the price of a stop market order is not a limit, it must not replace the stop price
		{types.OrderTypeStopMarket, "89000", "90000", bfxapi.OrderTypeExchangeStop, "90000", nil},
		{types.OrderTypeLimit, "89000", "0", bfxapi.OrderTypeExchangeLimit, "89000", nil},
		{types.OrderTypeMarket, "0", "0", bfxapi.OrderTypeExchangeMarket, nil, nil},
	} {
		t.Run(fmt.Sprintf("%s price=%s", tc.orderType, tc.price), func(t *testing.T) {
			var sent map[string]any
			transport := &httptesting.MockTransport{}
			transport.POST("/v2/auth/w/order/submit", func(req *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				if err := json.Unmarshal(body, &sent); err != nil {
					return nil, err
				}

				// the server returns the prices in the same fields
				price, auxLimit := "0", "0"
				if v, ok := sent["price"].(string); ok {
					price = v
				}
				if v, ok := sent["price_aux_limit"].(string); ok {
					auxLimit = v
				}
				return httptesting.BuildResponseString(http.StatusOK, fmt.Sprintf(
					`[1767060000000,"on-req",null,null,[[1001,null,1,"tBTCUST",1767060000000,1767060000000,-0.01,-0.01,"%s",null,null,null,0,"ACTIVE",null,null,%s,0,0,%s,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]],null,"SUCCESS","Submitting 1 orders."]`,
					sent["type"], price, auxLimit)), nil
			})

			ex := New("key", "secret")
			ex.client.HttpClient = &http.Client{Transport: transport}

			order, err := ex.SubmitOrder(context.Background(), types.SubmitOrder{
				Symbol: stopOrderTestSymbol, Side: types.SideTypeSell, Type: tc.orderType,
				Quantity: Number("0.01"), Price: Number(tc.price), StopPrice: Number(tc.stopPrice),
			})
			require.NoError(t, err)

			assert.Equal(t, string(tc.sentType), sent["type"])
			assert.Equal(t, tc.sentPrice, sent["price"])
			assert.Equal(t, tc.sentAuxLimit, sent["price_aux_limit"])

			// the created order has the prices of the submitted order
			assert.Equal(t, tc.orderType, order.Type)
			assert.Equal(t, Number(tc.stopPrice), order.StopPrice)
			if tc.orderType != types.OrderTypeStopMarket {
				assert.Equal(t, Number(tc.price), order.Price)
			}
		})
	}
}

func TestExchange_SubmitOrder_MissingStopOrderPrice(t *testing.T) {
	ex := New("key", "secret")
	ex.client.HttpClient = &http.Client{Transport: &httptesting.MockTransport{}}

	for _, order := range []types.SubmitOrder{
		{Type: types.OrderTypeStopMarket},
		{Type: types.OrderTypeStopLimit, Price: Number("89000")},
		{Type: types.OrderTypeStopLimit, StopPrice: Number("90000")},
	} {
		order.Symbol = stopOrderTestSymbol
		order.Side = types.SideTypeSell
		order.Quantity = Number("0.01")
		_, err := ex.SubmitOrder(context.Background(), order)
		assert.ErrorContains(t, err, "price is required")
	}
}

func Test_convertWsUserOrder_StopLimit(t *testing.T) {
	order := convertWsUserOrder(&bfxapi.UserOrder{
		OrderType:  bfxapi.OrderTypeExchangeStopLimit,
		AmountOrig: Number("-0.01"), Amount: Number("-0.01"),
		Price: Number("90000"), PriceAuxLimit: Number("89000"),
	})
	assert.Equal(t, types.OrderTypeStopLimit, order.Type)
	assert.Equal(t, Number("90000"), order.StopPrice)
	assert.Equal(t, Number("89000"), order.Price)
}
