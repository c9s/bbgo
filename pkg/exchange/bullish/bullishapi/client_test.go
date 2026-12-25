package bullishapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/testutil"
)

const (
	testKey     = "the-public-key"
	testSecret  = "the-secret"
	testAccount = "111000000000001"
)

// The expected signatures are computed with the algorithm of the official Python samples
// (session/generate_jwt_hmac.py and orders/create_order_hmac.py in
// github.com/bullish-exchange/api-examples):
//
//	hmac.new(secret, (ts + nonce + "GET" + path).encode(), sha256).hexdigest()
//	hmac.new(secret, sha256((ts + nonce + "POST" + path + body).encode()).hexdigest().encode(), sha256).hexdigest()
func TestSignLogin(t *testing.T) {
	got := signLogin([]byte(testSecret), "1798192107867", "1798192107", "GET", hmacLoginPath)
	assert.Equal(t, "427c168424bc4ddc88ea351720f943c4b1a025cdeac7d81e888270e89bb43439", got)
}

func TestSignCommand(t *testing.T) {
	body := []byte(`{"commandType":"V3CreateOrder","symbol":"BTCUSDC"}`)
	got := signCommand([]byte(testSecret), "1798192107867", "1798192107867000", "POST", "/trading-api/v2/orders", body)
	assert.Equal(t, "6091439dccc73c4f83aeaae717c6a7db8932675f20752b1d1ffb16eb557f51e8", got)
}

func TestNonceGenerator(t *testing.T) {
	var g nonceGenerator
	assert.Equal(t, uint64(100), g.Next(100))
	assert.Equal(t, uint64(101), g.Next(100), "the same clock value still increases")
	assert.Equal(t, uint64(102), g.Next(50), "a clock going backwards still increases")
	assert.Equal(t, uint64(200), g.Next(200))
}

func TestAuth(t *testing.T) {
	c := NewClient()
	assert.ErrorIs(t, c.Auth(" ", testSecret), errNoApiKey)
	assert.ErrorIs(t, c.Auth(testKey, ""), errNoApiSecret)
	assert.NoError(t, c.Auth(testKey, testSecret))

	_, err := NewClient().Session(context.Background())
	assert.ErrorIs(t, err, errNoApiKey, "logging in needs a key")
}

// mockClient returns an authenticated client on a mock transport, with a fixed clock.
func mockClient(t *testing.T) (*RestClient, *httptesting.MockTransport, *time.Time) {
	t.Helper()

	transport := &httptesting.MockTransport{}
	c := NewClient()
	c.HttpClient = &http.Client{Transport: transport}
	require.NoError(t, c.Auth(testKey, testSecret))

	now := time.UnixMilli(1798192107867)
	c.now = func() time.Time { return now }
	return c, transport, &now
}

func handleLogin(t *testing.T, transport *httptesting.MockTransport, logins *int) {
	transport.GET(hmacLoginPath, func(req *http.Request) (*http.Response, error) {
		*logins++

		ts, nonce := req.Header.Get("BX-TIMESTAMP"), req.Header.Get("BX-NONCE")
		assert.Equal(t, testKey, req.Header.Get("BX-PUBLIC-KEY"))
		assert.Equal(t, signLogin([]byte(testSecret), ts, nonce, "GET", hmacLoginPath), req.Header.Get("BX-SIGNATURE"))
		assert.Empty(t, req.Header.Get("Authorization"))

		return httptesting.BuildResponseJson(http.StatusOK, map[string]string{
			"authorizer": "03E02367E8C900000500000000000000",
			"token":      "jwt-" + strconv.Itoa(*logins),
		}), nil
	})
}

func TestSession_LoginOnceAndRenew(t *testing.T) {
	c, transport, now := mockClient(t)

	var logins int
	handleLogin(t, transport, &logins)

	ctx := context.Background()
	session, err := c.Session(ctx)
	require.NoError(t, err)
	assert.Equal(t, "jwt-1", session.Token)
	assert.Equal(t, "03E02367E8C900000500000000000000", session.Authorizer)

	_, err = c.Session(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, logins, "the session is reused")

	*now = now.Add(sessionLifetime)
	session, err = c.Session(ctx)
	require.NoError(t, err)
	assert.Equal(t, "jwt-2", session.Token, "the session is renewed before the JWT expires")
}

func TestSession_ConcurrentRequestsLogInOnce(t *testing.T) {
	c, transport, _ := mockClient(t)

	var logins int
	handleLogin(t, transport, &logins)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Session(context.Background())
			assert.NoError(t, err)
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, logins)
}

func TestSession_LoginFailure(t *testing.T) {
	c, transport, _ := mockClient(t)
	transport.GET(hmacLoginPath, func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusBadRequest,
			`{"message":"Invalid signature","errorCode":8008,"errorCodeName":"INVALID_SIGNATURE"}`), nil
	})

	_, err := c.Session(context.Background())
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Equal(t, int64(8008), apiErr.ErrorCode)
	assert.Equal(t, "INVALID_SIGNATURE", apiErr.ErrorCodeName)
}

func TestAuthenticatedRequest_GetCarriesTheBearerToken(t *testing.T) {
	c, transport, _ := mockClient(t)

	var logins int
	handleLogin(t, transport, &logins)
	c.SetRateLimitToken("rate-limit-token")

	transport.GET("/trading-api/v1/accounts/asset", func(req *http.Request) (*http.Response, error) {
		assert.Equal(t, "Bearer jwt-1", req.Header.Get("Authorization"))
		assert.Equal(t, "rate-limit-token", req.Header.Get("BX-RATELIMIT-TOKEN"))
		assert.Equal(t, testAccount, req.URL.Query().Get("tradingAccountId"))
		assert.Empty(t, req.Header.Get("BX-SIGNATURE"), "a query is not signed")
		return httptesting.BuildResponseString(http.StatusOK, readTestData(t, "asset_accounts.json")), nil
	})

	accounts, err := c.NewGetAssetAccountsRequest(testAccount).Do(context.Background())
	require.NoError(t, err)
	require.Len(t, accounts, 2)
	assert.Equal(t, "BTC", accounts[0].AssetSymbol)
	assert.Equal(t, fixedpoint.MustNewFromString("0.51"), accounts[0].AvailableQuantity)
	assert.Equal(t, fixedpoint.MustNewFromString("0.01"), accounts[0].LockedQuantity)
	assert.Equal(t, int64(1798191000456), accounts[0].UpdatedAtTimestamp.Time().UnixMilli())
}

func TestAuthenticatedRequest_CommandsAreSigned(t *testing.T) {
	c, transport, _ := mockClient(t)

	var logins int
	handleLogin(t, transport, &logins)

	var nonces []uint64
	transport.POST("/trading-api/v2/orders", func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)

		ts, nonce := req.Header.Get("BX-TIMESTAMP"), req.Header.Get("BX-NONCE")
		assert.Equal(t, "1798192107867", ts)
		assert.Equal(t, "Bearer jwt-1", req.Header.Get("Authorization"))
		assert.Equal(t, "true", req.Header.Get("BX-NONCE-WINDOW-ENABLED"))
		assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
		assert.Equal(t, signCommand([]byte(testSecret), ts, nonce, "POST", "/trading-api/v2/orders", body), req.Header.Get("BX-SIGNATURE"),
			"the signature covers the exact body sent")

		n, err := strconv.ParseUint(nonce, 10, 64)
		require.NoError(t, err)
		nonces = append(nonces, n)

		var fields map[string]any
		require.NoError(t, json.Unmarshal(body, &fields))
		assert.Equal(t, map[string]any{
			"commandType":      "V3CreateOrder",
			"tradingAccountId": testAccount,
			"symbol":           "BTCUSDC",
			"type":             "LIMIT",
			"side":             "BUY",
			"quantity":         "0.01",
			"price":            "50000",
			"timeInForce":      "GTC",
			"clientOrderId":    "1798190000000001",
		}, fields)

		return httptesting.BuildResponseString(http.StatusOK,
			`{"message":"Command acknowledged - CreateOrder","requestId":"633910976353665024","orderId":"633910775316480001","clientOrderId":"1798190000000001"}`), nil
	})

	for i := 0; i < 2; i++ {
		resp, err := c.NewCreateOrderRequest(testAccount).
			Symbol("BTCUSDC").
			OrderType(OrderTypeLimit).
			Side(SideBuy).
			Quantity("0.01").
			Price("50000").
			ClientOrderID("1798190000000001").
			Do(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "633910775316480001", resp.OrderID)
	}

	require.Len(t, nonces, 2)
	assert.Equal(t, uint64(1798192107867000), nonces[0], "the nonce is the clock in microseconds")
	assert.Greater(t, nonces[1], nonces[0], "nonces increase within the same microsecond")
}

func TestAuthenticatedRequest_UnauthorizedDropsTheSession(t *testing.T) {
	c, transport, _ := mockClient(t)

	var logins int
	handleLogin(t, transport, &logins)

	calls := 0
	transport.GET("/trading-api/v1/accounts/trading-accounts", func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			assert.Equal(t, "Bearer jwt-1", req.Header.Get("Authorization"))
			return httptesting.BuildResponseString(http.StatusUnauthorized, ""), nil
		}

		assert.Equal(t, "Bearer jwt-2", req.Header.Get("Authorization"))
		return httptesting.BuildResponseString(http.StatusOK, readTestData(t, "trading_accounts.json")), nil
	})

	_, err := c.NewGetTradingAccountsRequest().Do(context.Background())
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)

	accounts, err := c.NewGetTradingAccountsRequest().Do(context.Background())
	require.NoError(t, err, "the next request logs in again")
	assert.Equal(t, 2, logins)

	require.Len(t, accounts, 2)
	assert.False(t, accounts[0].Primary())
	assert.True(t, accounts[1].Primary())
	assert.Equal(t, "token-of-111000000000002", accounts[1].RateLimitToken)
	require.Len(t, accounts[1].TradeFeeRate, 1)
	assert.Equal(t, fixedpoint.MustNewFromString("0.0002"), accounts[1].TradeFeeRate[0].TakerFee)
}

func TestAPIError(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   APIError
		msg    string
	}{
		{
			name:   "error code",
			status: http.StatusTooManyRequests,
			body:   `{"errorCode": 96000, "errorCodeName": "RATE_LIMIT_EXCEEDED", "message": "Rate limit exceeded"}`,
			want:   APIError{StatusCode: 429, ErrorCode: ErrorCodeRateLimitExceeded, ErrorCodeName: "RATE_LIMIT_EXCEEDED", Message: "Rate limit exceeded"},
			msg:    "bullish api error: status 429, RATE_LIMIT_EXCEEDED (96000): Rate limit exceeded",
		},
		{
			name:   "parameter error of the market data endpoints",
			status: http.StatusBadRequest,
			body:   `{"type":"HttpInvalidParameterException","message":"HTTP_INVALID_PARAMETER: '4h' is not a valid time bucket"}`,
			want:   APIError{StatusCode: 400, Type: "HttpInvalidParameterException", Message: "HTTP_INVALID_PARAMETER: '4h' is not a valid time bucket"},
			msg:    "bullish api error: status 400, HttpInvalidParameterException: HTTP_INVALID_PARAMETER: '4h' is not a valid time bucket",
		},
		{
			name:   "no body",
			status: http.StatusNotFound,
			want:   APIError{StatusCode: 404},
			msg:    "bullish api error: status 404",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := newAPIError(tc.status, []byte(tc.body))
			tc.want.Body = []byte(tc.body)
			assert.Equal(t, &tc.want, got)
			assert.Equal(t, tc.msg, got.Error())
		})
	}
}

func TestCancelOrderRequest(t *testing.T) {
	c, transport, _ := mockClient(t)

	var logins int
	handleLogin(t, transport, &logins)

	transport.POST("/trading-api/v2/command", func(req *http.Request) (*http.Response, error) {
		var fields map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&fields))
		assert.Equal(t, map[string]any{
			"commandType":      "V3CancelOrder",
			"tradingAccountId": testAccount,
			"symbol":           "BTCUSDC",
			"orderId":          "633910775316480001",
		}, fields)
		return httptesting.BuildResponseString(http.StatusOK,
			`{"message":"Command acknowledged - CancelOrder","requestId":"633910976353665025","orderId":"633910775316480001","commandType":"V3CancelOrder"}`), nil
	})

	resp, err := c.NewCancelOrderRequest(testAccount, "BTCUSDC").OrderID("633910775316480001").Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "V3CancelOrder", resp.CommandType)
}

func TestGetCandlesRequest_Query(t *testing.T) {
	c, transport, _ := mockClient(t)

	transport.GET("/trading-api/v1/markets/BTCUSDC/candle", func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		assert.Equal(t, "1h", q.Get("timeBucket"))
		assert.Equal(t, "2024-12-31T23:59:59.999Z", q.Get("createdAtDatetime[gte]"), "the exclusive bounds are widened")
		assert.Equal(t, "2025-01-01T05:00:00.001Z", q.Get("createdAtDatetime[lte]"))
		assert.Equal(t, "true", q.Get("_metaData"))
		assert.Equal(t, "100", q.Get("_pageSize"))
		assert.Equal(t, "cursor", q.Get("_nextPage"))
		assert.Empty(t, req.Header.Get("Authorization"), "market data is public")
		return httptesting.BuildResponseString(http.StatusOK, readTestData(t, "candles.json")), nil
	})

	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	page, err := c.NewGetCandlesRequest("BTCUSDC", TimeBucket1h).
		TimeRange(start.In(time.FixedZone("UTC+8", 8*3600)), start.Add(5*time.Hour)).
		PageSize(PageSize100).
		NextPage("cursor").
		Do(context.Background())
	require.NoError(t, err)
	require.Len(t, page.Data, 3)
	assert.True(t, page.Data[0].CreatedAtTimestamp.Time().After(page.Data[1].CreatedAtTimestamp.Time()), "newest first")
	assert.NotEmpty(t, page.Links.NextPage())
}

func TestGetCandlesRequest_InvalidPageSize(t *testing.T) {
	c, _, _ := mockClient(t)
	_, err := c.NewGetCandlesRequest("BTCUSDC", TimeBucket1m).
		TimeRange(time.Now().Add(-time.Hour), time.Now()).
		PageSize(PageSize(1000)).
		Do(context.Background())
	assert.Error(t, err)
}

func readTestData(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(data)
}

// TestClient_Integration runs against the live API with BULLISH_API_KEY, BULLISH_API_SECRET
// (an HMAC key) and BULLISH_TRADING_ACCOUNT_ID. It only reads.
func TestClient_Integration(t *testing.T) {
	if b, _ := strconv.ParseBool(os.Getenv("CI")); b {
		t.Skip("skip test for CI")
	}

	key, secret, ok := testutil.IntegrationTestConfigured(t, "BULLISH")
	if !ok {
		t.Skip("BULLISH_API_KEY and BULLISH_API_SECRET are not configured")
	}

	c := NewClient()
	require.NoError(t, c.Auth(key, secret))

	ctx := context.Background()
	accounts, err := c.NewGetTradingAccountsRequest().Do(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, accounts)

	accountID := os.Getenv("BULLISH_TRADING_ACCOUNT_ID")
	if accountID == "" {
		accountID = accounts[0].TradingAccountID
	}

	_, err = c.NewGetAssetAccountsRequest(accountID).Do(ctx)
	require.NoError(t, err)

	_, err = c.NewGetOrdersRequest(accountID).Status(OrderStatusOpen).Do(ctx)
	require.NoError(t, err)

	_, err = c.NewGetTradesRequest(accountID).Do(ctx)
	require.NoError(t, err)
}
