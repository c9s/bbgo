package krakenapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

// The documented example from https://docs.kraken.com/exchange/guides/rest/authentication.md.
// The secret is the documentation's example key, not a real credential.
const (
	docSecret    = "kQH5HW/8p1uGOVjbgWA7FunAmGO8lsSUXNsu3eow76sz84Q18fWxnyRzBHCd3pd5nE9qa99HAZtuZuj6F1huXg==" // pragma: allowlist secret
	docNonce     = uint64(1616492376594)
	docPath      = "/0/private/AddOrder"
	docPayload   = "nonce=1616492376594&ordertype=limit&pair=XBTUSD&price=37500&type=buy&volume=1.25"
	docSignature = "4/dpxb3iT4tp/ZCVEwSnEsLxx0bqyhLpdfOpc6fn7OR8+UClSV5n9E6aSS8MPtnRfp32bAb0nmbRn6H8ndwLUQ=="
)

func TestSign_DocumentedExample(t *testing.T) {
	secret, err := base64.StdEncoding.DecodeString(docSecret)
	require.NoError(t, err)

	assert.Equal(t, docSignature, sign(secret, docPath, docNonce, []byte(docPayload)))
}

func TestAuth(t *testing.T) {
	c := NewClient()
	assert.ErrorIs(t, c.Auth("", docSecret), errNoApiKey)
	assert.ErrorIs(t, c.Auth("key", ""), errNoApiSecret)
	assert.Error(t, c.Auth("key", "not base64!"))
	assert.NoError(t, c.Auth(" key ", " "+docSecret+"\n"))
	assert.Equal(t, "key", c.key)
}

func TestNewAuthenticatedRequest(t *testing.T) {
	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	var captured *http.Request
	var capturedBody []byte

	transport := &httptesting.MockTransport{}
	transport.POST(docPath, func(req *http.Request) (*http.Response, error) {
		captured = req
		capturedBody, _ = io.ReadAll(req.Body)
		return httptesting.BuildResponseString(http.StatusOK, readTestdata(t, "add_order.json")), nil
	})
	c.HttpClient.Transport = transport

	resp, err := c.NewAddOrderRequest().
		Pair("XBTUSD").
		Side(SideBuy).
		OrderType(OrderTypeLimit).
		Volume("1.25").
		Price("37500").
		ClientOrderID("bbgo-1").
		Do(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"OU22CG-KLAF2-FWUDD7"}, resp.TxID)
	assert.Equal(t, "buy 1.45 XBTUSD @ limit 27500.0", resp.Description.Order)

	require.NotNil(t, captured)
	assert.Equal(t, "application/json", captured.Header.Get("Content-Type"))
	assert.Equal(t, "my-key", captured.Header.Get("API-Key"))

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(capturedBody, &body))
	assert.Equal(t, map[string]interface{}{
		"nonce":     body["nonce"],
		"pair":      "XBTUSD",
		"type":      "buy",
		"ordertype": "limit",
		"volume":    "1.25",
		"price":     "37500",
		"cl_ord_id": "bbgo-1",
	}, body)

	// the nonce is a JSON number, and the signature covers the body bytes as sent
	nonce, ok := body["nonce"].(float64)
	require.True(t, ok, "nonce should be a JSON number")
	assert.Equal(t, sign(c.secret, docPath, uint64(nonce), capturedBody), captured.Header.Get("API-Sign"))
}

func TestNewAuthenticatedRequest_NoCredentials(t *testing.T) {
	c := NewClient()
	_, err := c.NewGetBalanceExRequest().Do(context.Background())
	assert.ErrorIs(t, err, errNoApiKey)
}

func TestNewAuthenticatedRequest_PublicPath(t *testing.T) {
	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	_, err := c.NewAuthenticatedRequest(context.Background(), "POST", "/0/public/Time", nil, nil)
	assert.Error(t, err)
}

func TestNonceGenerator(t *testing.T) {
	var g nonceGenerator

	var mu sync.Mutex
	seen := map[uint64]struct{}{}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			var last uint64
			for j := 0; j < 500; j++ {
				n := g.Next()
				if n <= last {
					t.Errorf("nonce did not increase: %d after %d", n, last)
				}
				last = n

				mu.Lock()
				seen[n] = struct{}{}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	assert.Len(t, seen, 8*500, "every nonce should be unique")
}

func TestCallCost(t *testing.T) {
	assert.Equal(t, 0, callCost("/0/private/AddOrder"))
	assert.Equal(t, 0, callCost("/0/private/CancelOrder"))
	assert.Equal(t, 2, callCost("/0/private/TradesHistory"))
	assert.Equal(t, 2, callCost("/0/private/Ledgers"))
	assert.Equal(t, 1, callCost("/0/private/BalanceEx"))
	assert.Equal(t, 1, callCost("/0/private/OpenOrders"))
}

func TestAPIResponse_Validate(t *testing.T) {
	assert.NoError(t, APIResponse{}.Validate())
	assert.NoError(t, APIResponse{Error: []string{"WGeneral:Deprecated"}}.Validate())

	err := APIResponse{Error: []string{"WGeneral:Deprecated", ErrUnknownOrder}}.Validate()
	require.Error(t, err)

	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, apiErr.Has(ErrUnknownOrder))
	assert.False(t, apiErr.Has("WGeneral:Deprecated"))
	assert.Equal(t, "kraken api error: EOrder:Unknown order", err.Error())
}

func TestDo_ErrorEnvelope(t *testing.T) {
	c := NewClient()
	require.NoError(t, c.Auth("my-key", docSecret))

	transport := &httptesting.MockTransport{}
	transport.POST("/0/private/CancelOrder", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK, `{"error":["EOrder:Unknown order"]}`), nil
	})
	c.HttpClient.Transport = transport

	_, err := c.NewCancelOrderRequest().TxID("OXXXXX-XXXXX-XXXXXX").Do(context.Background())

	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, apiErr.Has(ErrUnknownOrder))
}
