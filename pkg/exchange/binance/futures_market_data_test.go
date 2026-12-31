package binance

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/testing/testhelper"
	"github.com/c9s/bbgo/pkg/types"
)

func newFuturesMockExchange() (*Exchange, *httptesting.MockTransport) {
	transport := &httptesting.MockTransport{}
	client := binanceapi.NewFuturesRestClient("https://fapi.binance.test")
	client.HttpClient = &http.Client{Transport: transport}
	client.Auth("key", "secret", nil)
	return &Exchange{futuresClient2: client}, transport
}

func TestExchange_QueryFuturesFundingInfo(t *testing.T) {
	ex, transport := newFuturesMockExchange()
	transport.GET("/fapi/v1/fundingInfo", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK, `[
			{"symbol":"GTCUSDT","adjustedFundingRateCap":"0.02000000","adjustedFundingRateFloor":"-0.03000000",
			 "fundingIntervalHours":4,"disclaimer":false,"updateTime":1791950460152},
			{"symbol":"BTCUSDT","adjustedFundingRateCap":"0.003","adjustedFundingRateFloor":"-0.003",
			 "fundingIntervalHours":8,"disclaimer":false,"updateTime":null}
		]`), nil
	})

	infos, err := ex.QueryFuturesFundingInfo(context.Background())
	require.NoError(t, err)
	require.Len(t, infos, 2)

	assert.Equal(t, types.ExchangeBinance, infos[0].Exchange)
	assert.Equal(t, "GTCUSDT", infos[0].Symbol)
	assert.Equal(t, testhelper.Number("0.02").String(), infos[0].FundingRateCap.String())
	assert.Equal(t, testhelper.Number("-0.03").String(), infos[0].FundingRateFloor.String())
	assert.Equal(t, 4, infos[0].FundingIntervalHours)
	assert.Equal(t, int64(1791950460152), infos[0].UpdateTime.UnixMilli())

	assert.Equal(t, "BTCUSDT", infos[1].Symbol)
	assert.Equal(t, 8, infos[1].FundingIntervalHours)
	assert.True(t, infos[1].UpdateTime.IsZero())
}

func TestExchange_QueryTakerBuySellVolumes(t *testing.T) {
	ex, transport := newFuturesMockExchange()
	var query url.Values
	transport.GET("/futures/data/takerlongshortRatio", func(req *http.Request) (*http.Response, error) {
		query = req.URL.Query()
		return httptesting.BuildResponseString(http.StatusOK, `[
			{"buySellRatio":"0.9749","sellVol":"96297.8360","buyVol":"93876.7870","timestamp":1798502400000},
			{"buySellRatio":"1.0456","sellVol":"113181.7160","buyVol":"118347.6930","timestamp":1798588800000}
		]`), nil
	})

	start, end := time.UnixMilli(1798502400000), time.UnixMilli(1798588800000)
	volumes, err := ex.QueryTakerBuySellVolumes(context.Background(), "BTCUSDT", types.Interval1d,
		types.TradeQueryOptions{StartTime: &start, EndTime: &end, Limit: 2})
	require.NoError(t, err)

	assert.Equal(t, "BTCUSDT", query.Get("symbol"))
	assert.Equal(t, "1d", query.Get("period"))
	assert.Equal(t, "2", query.Get("limit"))
	assert.Equal(t, "1798502400000", query.Get("startTime"))
	assert.Equal(t, "1798588800000", query.Get("endTime"))

	// the order of the response is kept
	require.Len(t, volumes, 2)
	assert.Equal(t, types.ExchangeBinance, volumes[0].Exchange)
	assert.Equal(t, "BTCUSDT", volumes[0].Symbol)
	assert.Equal(t, testhelper.Number("0.9749").String(), volumes[0].BuySellRatio.String())
	assert.Equal(t, testhelper.Number("93876.787").String(), volumes[0].BuyVol.String())
	assert.Equal(t, testhelper.Number("96297.836").String(), volumes[0].SellVol.String())
	assert.Equal(t, int64(1798502400000), volumes[0].Time.UnixMilli())
	assert.Equal(t, int64(1798588800000), volumes[1].Time.UnixMilli())
}
