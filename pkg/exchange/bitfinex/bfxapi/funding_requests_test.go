package bfxapi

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

// mockFundingService replies body to the requests of the path, and returns the last request with its payload
func mockFundingService(t *testing.T, method, path, body string) (service *FundingService, query, payload *string) {
	query, payload = new(string), new(string)
	handler := func(req *http.Request) (*http.Response, error) {
		*query = req.URL.RawQuery
		if req.Body != nil {
			data, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			*payload = string(data)
		}

		return httptesting.SetHeader(httptesting.BuildResponseString(http.StatusOK, body), "Content-Type", "application/json"), nil
	}

	transport := &httptesting.MockTransport{}
	if method == http.MethodGet {
		transport.GET(path, handler)
	} else {
		transport.POST(path, handler)
	}

	client := NewClient().Auth("key", "secret")
	client.HttpClient = &http.Client{Transport: transport}
	return client.Funding(), query, payload
}

var (
	testStart = time.UnixMilli(1574013661000)
	testEnd   = time.UnixMilli(1574079687000)
)

func TestCancelAllFundingOffersRequest(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/w/funding/offer/cancel/all",
		`[1573911972518,"foc_all-req",null,null,null,null,"SUCCESS","All (8) submitted for cancellation; waiting for confirmation."]`)

	resp, err := c.NewCancelAllFundingOffersRequest().Currency("UST").Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"currency":"UST"}`, *payload)
	assert.Equal(t, "foc_all-req", resp.Type)
	assert.Equal(t, "SUCCESS", resp.Status)
	assert.Equal(t, "All (8) submitted for cancellation; waiting for confirmation.", *resp.Text)

	_, err = c.NewCancelAllFundingOffersRequest().Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, *payload)
}

func TestKeepFundingRequest(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/w/funding/keep",
		`[1573914639029,"fk-req",null,null,null,null,"SUCCESS","Credit updated"]`)

	resp, err := c.NewKeepFundingRequest().FundingType(FundingTypeCredit).Ids([]int64{1234}).Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"credit","id":[1234]}`, *payload)
	assert.Equal(t, "SUCCESS", resp.Status)

	_, err = c.NewKeepFundingRequest().FundingType(FundingTypeLoan).Changes(map[string]int{"1234": 1, "1235": 0}).
		Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"loan","changes":{"1234":1,"1235":0}}`, *payload)
}

func TestGetFundingLoanHistoryRequest(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/r/funding/loans/fUST/hist",
		`[[3027653,"fUST",-1,1574077517000,1574077517000,100,null,"CLOSED",null,null,null,0,2,null,null,0,null,null,0,null,0]]`)

	loans, err := c.NewGetFundingLoanHistoryRequest().Symbol("fUST").Start(testStart).End(testEnd).Limit(500).
		Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"start":"1574013661000","end":"1574079687000","limit":500}`, *payload)
	require.Len(t, loans, 1)
	assert.Equal(t, FundingSideBorrower, loans[0].Side)
	assert.Equal(t, "CLOSED", loans[0].Status)
	assert.Nil(t, loans[0].OpenedAt)

	_, err = c.NewGetFundingLoanHistoryRequest().Do(context.Background())
	assert.Error(t, err, "the symbol is required")
}

func TestGetFundingCreditHistoryRequest(t *testing.T) {
	c, _, _ := mockFundingService(t, http.MethodPost, "/v2/auth/r/funding/credits/fUSD/hist",
		`[[171988300,"fUSD",1,1574013661000,1574079687000,50,null,"CLOSED (expired)","FIXED",null,null,0.00024799,2,
			1574013661000,1574078487000,0,null,null,0,null,0,"tEOSUSD"]]`)

	credits, err := c.NewGetFundingCreditHistoryRequest().Symbol("fUSD").Do(context.Background())
	require.NoError(t, err)
	require.Len(t, credits, 1)
	assert.Equal(t, "CLOSED (expired)", credits[0].Status)
	assert.Equal(t, "0.00024799", credits[0].Rate.String())
	assert.Equal(t, testStart.UnixMilli(), credits[0].OpenedAt.Time().UnixMilli())
}

func TestGetFundingOfferHistoryBySymbolRequest(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/r/funding/offers/fUSD/hist",
		`[[653170899,"fUSD",1574013661000,1574079687000,0,-57.9,null,null,null,null,"EXECUTED at 0.0368% (57.9)",
			null,null,null,0.000369,2,0,0,null,0,null]]`)

	offers, err := c.NewGetFundingOfferHistoryBySymbolRequest().Symbol("fUSD").Limit(10).Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"limit":10}`, *payload)
	require.Len(t, offers, 1)
	assert.True(t, offers[0].OfferStatus.Is(FundingOfferStatusExecuted))
	assert.False(t, offers[0].OfferStatus.Is(FundingOfferStatusCanceled))
	assert.Equal(t, "-57.9", offers[0].AmountOrig.String())
}

func TestGetFundingTradeHistoryRequest(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/r/funding/trades/fUST/hist",
		`[[636040,"fUST",1574077528000,41237922,-100,0.0024,2,null]]`)

	trades, err := c.NewGetFundingTradeHistoryRequest().Symbol("fUST").Start(testStart).Sort(1).Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"start":"1574013661000","sort":1}`, *payload)
	require.Len(t, trades, 1)
	assert.Equal(t, int64(41237922), trades[0].OfferID)
}

func TestAutoRenewFundingResponse(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/w/funding/auto",
		`[1574075756185,"fa-req",null,null,["UST",2,0,350.5],null,"SUCCESS","Auto-renew of UST offers activated"]`)

	resp, err := c.NewAutoRenewFundingRequest().Status(1).Currency("UST").Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"status":1,"currency":"UST"}`, *payload)
	assert.Equal(t, "350.5", resp.Offer.Threshold.String())
}

func TestGetAvailableFundingBalanceRequest(t *testing.T) {
	c, _, payload := mockFundingService(t, http.MethodPost, "/v2/auth/calc/order/avail", `[0.8056309]`)

	resp, err := c.NewGetAvailableFundingBalanceRequest().Symbol("fUSD").Do(context.Background())
	require.NoError(t, err)
	assert.JSONEq(t, `{"symbol":"fUSD","type":"FUNDING"}`, *payload)
	assert.Equal(t, "0.8056309", resp.Amount.String())
}

// the public responses below are recorded from the exchange

func TestGetFundingStatsRequest(t *testing.T) {
	c, query, _ := mockFundingService(t, http.MethodGet, "/v2/funding/stats/fUST/hist",
		`[[1798715100000,null,null,9.5e-7,76.85,null,null,487328964.30079854,485815376.2219776,null,null,36311698.5917034]]`)

	stats, err := c.NewGetFundingStatsRequest().Symbol("fUST").Start(testStart).Limit(1).Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "limit=1&start=1574013661000", *query)
	require.Len(t, stats, 1)
	assert.Equal(t, 0.00034675, stats[0].DailyFRR().Float64())
	assert.Equal(t, 76.85, stats[0].AveragePeriod.Float64())
	assert.InDelta(t, 487328964.3, stats[0].FundingAmount.Float64(), 0.01)
	assert.InDelta(t, 485815376.22, stats[0].FundingAmountUsed.Float64(), 0.01)
	assert.InDelta(t, 36311698.59, stats[0].FundingBelowThreshold.Float64(), 0.01)
}

func TestGetFundingSizeHistoryRequest(t *testing.T) {
	assert.Equal(t, "funding.size:1m:fUST", FundingSizeKey("fUST"))
	assert.Equal(t, "credits.size:1m:fUST", CreditsSizeKey("fUST"))

	c, query, _ := mockFundingService(t, http.MethodGet, "/v2/stats1/credits.size.sym:1m:fUST:tBTCUST/hist",
		`[[1798716420000,453560146.02949935],[1798716360000,453560146.02949935]]`)

	sizes, err := c.NewGetFundingSizeHistoryRequest().Key(CreditsSizeByPairKey("fUST", "tBTCUST")).Limit(2).
		Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "limit=2", *query)
	require.Len(t, sizes, 2)
	assert.InDelta(t, 453560146.03, sizes[0].Amount.Float64(), 0.01)
}

func TestGetFundingTickerRequest(t *testing.T) {
	c, _, _ := mockFundingService(t, http.MethodGet, "/v2/ticker/fUST",
		`[0.0003457068493150685,0.00013,120,6899623.02722291,0.00018135,2,4614542.67685995,0.00006619,0.5035,0.00019765,
			17987051.13740284,0.00034615,0.0000195,null,null,21746489.97445358,1545390496657]`)

	ticker, err := c.NewGetFundingTickerRequest().Symbol("fUST").Do(context.Background())
	require.NoError(t, err)
	assert.InDelta(t, 0.0003457, ticker.FRR.Float64(), 1e-7)
	assert.Equal(t, "0.00013", ticker.Bid.String())
	assert.Equal(t, "120", ticker.BidPeriod.String())
	assert.Equal(t, "0.00018135", ticker.Ask.String())
	assert.Equal(t, "0.0000195", ticker.Low.String())
	require.NotNil(t, ticker.FRRAmountAvailable)
	assert.InDelta(t, 21746489.97, ticker.FRRAmountAvailable.Float64(), 0.01)
}

func TestGetFundingBookRequests(t *testing.T) {
	c, query, _ := mockFundingService(t, http.MethodGet, "/v2/book/fUST/R0",
		`[[5216325385,120,0.00013,-70000],[5216611369,2,0.00018273,5000]]`)

	raw, err := c.NewGetRawFundingBookRequest().Symbol("fUST").Length(1).Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "len=1", *query)
	require.Len(t, raw, 2)
	assert.Equal(t, int64(5216325385), raw[0].OfferID)
	assert.Equal(t, 120, raw[0].Period)
	assert.Equal(t, "0.00013", raw[0].Rate.String())
	assert.Equal(t, "-70000", raw[0].Amount.String())

	c, query, _ = mockFundingService(t, http.MethodGet, "/v2/book/fUST/P0",
		`[[0.00013,120,1,-70000],[0.00018273,2,1,5000]]`)

	book, err := c.NewGetBookRequest().Symbol("fUST").Precision("P0").Length(1).Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "len=1", *query, "the exchange ignores any other name of the parameter")
	require.Len(t, book.FundingEntries, 2)
	assert.Equal(t, int64(120), book.FundingEntries[0].Period)
}
