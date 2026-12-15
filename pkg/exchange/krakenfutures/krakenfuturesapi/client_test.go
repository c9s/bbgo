package krakenfuturesapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

// docSecret is the example api secret of the Derivatives REST guide.
const docSecret = "rttp4AzwRfYEdQ7R7X8Z/04Y4TZPa97pqCypi3xXxAqftygftnI6H9yGV+OcUOOJeFtZkr8mVwbAndU3Kz4Q+eG" // pragma: allowlist secret

// The public fixtures (instruments, tickers, orderbook, candles) are live captures, trimmed.
// accounts, openpositions, openorders, sendorder*, cancelorder, cancelallorders, fills and
// leveragepreferences are the examples of the OpenAPI spec; orders_status and the history
// fixtures follow the spec's schema, which has no example.

func readTestdata(t *testing.T, name string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(data)
}

type capturedRequest struct {
	mu   sync.Mutex
	req  *http.Request
	body string
}

func (c *capturedRequest) get() (*http.Request, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.req, c.body
}

// newMockClient returns an authenticated client whose transport answers the given method and
// path with the fixture, and records the request.
func newMockClient(t *testing.T, method, path, fixture string) (*RestClient, *capturedRequest) {
	t.Helper()

	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	captured := &capturedRequest{}
	handler := func(req *http.Request) (*http.Response, error) {
		var body []byte
		if req.Body != nil {
			body, _ = io.ReadAll(req.Body)
		}

		captured.mu.Lock()
		captured.req = req
		captured.body = string(body)
		captured.mu.Unlock()
		return httptesting.BuildResponseString(http.StatusOK, readTestdata(t, fixture)), nil
	}

	transport := &httptesting.MockTransport{}
	switch method {
	case http.MethodGet:
		transport.GET(path, handler)
	case http.MethodPost:
		transport.POST(path, handler)
	case http.MethodPut:
		transport.PUT(path, handler)
	}

	c.HttpClient.Transport = transport
	return c, captured
}

func num(s string) fixedpoint.Value {
	return fixedpoint.MustNewFromString(s)
}

// expectedAuthent recomputes Authent from the documented steps, independently of sign:
//  1. concatenate postData + Nonce + endpointPath
//  2. hash the result with SHA-256
//  3. base64-decode the api secret
//  4. HMAC-SHA-512 the hash with the decoded secret
//  5. base64-encode the result
func expectedAuthent(t *testing.T, postData, nonce, endpointPath string) string {
	t.Helper()

	step2 := sha256.Sum256([]byte(postData + nonce + endpointPath))
	key, err := base64.RawStdEncoding.DecodeString(docSecret)
	require.NoError(t, err)
	mac := hmac.New(sha512.New, key)
	mac.Write(step2[:])
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestSign(t *testing.T) {
	key, err := decodeSecret(docSecret)
	require.NoError(t, err)

	postData := "orderType=lmt&side=buy&size=1&symbol=pf_xbtusd&limitPrice=9400"
	assert.Equal(t,
		expectedAuthent(t, postData, "1415957147987", "/api/v3/sendorder"),
		sign(key, postData, "1415957147987", "/api/v3/sendorder"))
}

func TestSigningPath(t *testing.T) {
	// as the official SDK: strings.TrimPrefix(endpointPath, "/derivatives")
	assert.Equal(t, "/api/v3/sendorder", signingPath("/derivatives/api/v3/sendorder"))
	assert.Equal(t, "/api/v3/orders/status", signingPath("/derivatives/api/v3/orders/status"))
	assert.Equal(t, "/api/history/v3/executions", signingPath("/api/history/v3/executions"))
}

func TestAuth(t *testing.T) {
	c := NewClient()
	assert.Error(t, c.Auth("", docSecret))
	assert.Error(t, c.Auth("key", ""))
	assert.Error(t, c.Auth("key", "not base64!"))
	assert.NoError(t, c.Auth(" key ", " "+docSecret+" "), "the documented secret has no padding")
	assert.NoError(t, c.Auth("key", docSecret+"=="), "with the padding")
	assert.Equal(t, "key", c.key)

	_, err := NewClient().NewGetAccountsRequest().Do(context.Background())
	assert.Error(t, err, "an authenticated request needs credentials")
}

// TestAuthenticatedRequest_Post checks a POST: the parameters go in a form body, and Authent
// signs that body, the nonce and the path without /derivatives.
func TestAuthenticatedRequest_Post(t *testing.T) {
	c, captured := newMockClient(t, http.MethodPost, "/derivatives/api/v3/sendorder", "sendorder.json")

	_, err := c.NewSendOrderRequest().
		OrderType(OrderTypePostOnly).
		Symbol("PF_XBTUSD").
		Side(SideBuy).
		Size("0.0010").
		LimitPrice("24000.5").
		CliOrdID("bbgo test/1").
		ReduceOnly(false).
		Do(context.Background())
	require.NoError(t, err)

	req, body := captured.get()
	assert.Equal(t, http.MethodPost, req.Method)
	assert.Empty(t, req.URL.RawQuery, "the parameters go in the body")
	assert.Equal(t, "application/x-www-form-urlencoded", req.Header.Get("Content-Type"))
	assert.Equal(t,
		"cliOrdId=bbgo%20test%2F1&limitPrice=24000.5&orderType=post&reduceOnly=false&side=buy&size=0.0010&symbol=PF_XBTUSD",
		body, "sorted, url-encoded, a space as %20")

	assert.Equal(t, "my-key", req.Header.Get("APIKey"))
	nonce := req.Header.Get("Nonce")
	require.NotEmpty(t, nonce)
	assert.Equal(t, expectedAuthent(t, body, nonce, "/api/v3/sendorder"), req.Header.Get("Authent"))

	form, err := url.ParseQuery(body)
	require.NoError(t, err)
	assert.Equal(t, "bbgo test/1", form.Get("cliOrdId"))
}

// TestAuthenticatedRequest_Get checks a GET: the parameters go in the query string, which is
// what Authent signs.
func TestAuthenticatedRequest_Get(t *testing.T) {
	c, captured := newMockClient(t, http.MethodGet, "/derivatives/api/v3/fills", "fills.json")

	_, err := c.NewGetFillsRequest().LastFillTime("2026-12-13T00:00:00.000Z").Do(context.Background())
	require.NoError(t, err)

	req, body := captured.get()
	assert.Empty(t, body)
	assert.Empty(t, req.Header.Get("Content-Type"))
	assert.Equal(t, "lastFillTime=2026-12-13T00%3A00%3A00.000Z", req.URL.RawQuery)
	assert.Equal(t, expectedAuthent(t, req.URL.RawQuery, req.Header.Get("Nonce"), "/api/v3/fills"), req.Header.Get("Authent"))
}

func TestAuthenticatedRequest_HistoryPath(t *testing.T) {
	c, captured := newMockClient(t, http.MethodGet, "/api/history/v3/executions", "history_executions.json")

	_, err := c.NewGetExecutionEventsRequest().Since(1797000000000).Sort(SortAsc).Count(10).Do(context.Background())
	require.NoError(t, err)

	req, _ := captured.get()
	assert.Equal(t, "count=10&since=1797000000000&sort=asc", req.URL.RawQuery)
	assert.Equal(t,
		expectedAuthent(t, req.URL.RawQuery, req.Header.Get("Nonce"), "/api/history/v3/executions"),
		req.Header.Get("Authent"), "the history paths are signed as they are")
}

func TestAuthenticatedRequest_ArrayParameter(t *testing.T) {
	c, captured := newMockClient(t, http.MethodPost, "/derivatives/api/v3/orders/status", "orders_status.json")

	_, err := c.NewGetOrdersStatusRequest().OrderIDs([]string{"b", "a"}).Do(context.Background())
	require.NoError(t, err)

	_, body := captured.get()
	assert.Equal(t, "orderIds=b&orderIds=a", body, "a slice is a repeated key, in order")
}

func TestNonceGenerator(t *testing.T) {
	var g nonceGenerator
	var mu sync.Mutex
	seen := map[uint64]bool{}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				n := g.Next()
				mu.Lock()
				assert.False(t, seen[n], "nonce %d reused", n)
				seen[n] = true
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	assert.Len(t, seen, 1600)
	assert.InDelta(t, time.Now().UnixMilli(), int64(g.Next()), 5000)
}

func TestEndpointCost(t *testing.T) {
	c := NewClient()

	cases := []struct {
		method, path string
		limiter      bool
		cost         int
	}{
		{http.MethodPost, "/derivatives/api/v3/sendorder", true, 10},
		{http.MethodPost, "/derivatives/api/v3/cancelorder", true, 10},
		{http.MethodPost, "/derivatives/api/v3/cancelallorders", true, 25},
		{http.MethodGet, "/derivatives/api/v3/accounts", true, 2},
		{http.MethodGet, "/derivatives/api/v3/openpositions", true, 2},
		{http.MethodPut, "/derivatives/api/v3/leveragepreferences", true, 10},
		{http.MethodGet, "/api/history/v3/executions", true, 1},
		{http.MethodGet, "/api/charts/v1/trade/PF_XBTUSD/1m", false, 0},
	}

	for _, tc := range cases {
		limiter, cost := c.endpointCost(tc.method, tc.path)
		assert.Equal(t, tc.limiter, limiter != nil, tc.path)
		assert.Equal(t, tc.cost, cost, tc.path)
	}

	derivatives, _ := c.endpointCost(http.MethodGet, "/derivatives/api/v3/accounts")
	history, _ := c.endpointCost(http.MethodGet, "/api/history/v3/orders")
	assert.NotSame(t, derivatives, history, "separate pools")
}

func TestAPIResponse_Validate(t *testing.T) {
	assert.NoError(t, APIResponse{Result: "success"}.Validate())
	assert.NoError(t, APIResponse{}.Validate(), "the history api has no envelope")

	err := APIResponse{Result: "error", Error: ErrAPILimitExceeded}.Validate()
	require.Error(t, err)

	var apiErr *APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, ErrAPILimitExceeded, apiErr.Code)
	assert.Contains(t, err.Error(), "apiLimitExceeded")
}

func TestErrorEnvelope(t *testing.T) {
	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	transport := &httptesting.MockTransport{}
	transport.GET("/derivatives/api/v3/accounts", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK,
			`{"result":"error","serverTime":"2026-12-13T19:44:18.438Z","error":"authenticationError"}`), nil
	})
	c.HttpClient.Transport = transport

	_, err := c.NewGetAccountsRequest().Do(context.Background())
	require.Error(t, err)

	var apiErr *APIError
	require.True(t, errors.As(err, &apiErr))
	assert.Equal(t, ErrAuthenticationError, apiErr.Code)
}
