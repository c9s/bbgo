package binance

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/exchange/binance/binanceapi"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/c9s/bbgo/pkg/types"
)

const migratedMarginStreamBody = `{"code":-3086,"msg":"Listen key operations on this endpoint are not available for this account because its Margin User Data Stream has been migrated. Use POST/PUT/DELETE /sapi/v2/margin/listen-key to create, refresh, or close a listen key."}`

func newMarginTestStream(transport *httptesting.MockTransport, isolated bool) *Stream {
	client2 := binanceapi.NewClient("https://api.binance.test")
	client2.Auth("test-key", "test-secret", nil)
	client2.HttpClient = &http.Client{Transport: transport}

	ex := &Exchange{client2: client2}
	ex.MarginSettings = types.MarginSettings{IsMargin: true}
	if isolated {
		ex.IsIsolatedMargin = true
		ex.IsolatedMarginSymbol = "BTCUSDT"
	}

	return &Stream{exchange: ex, StandardStream: types.NewStandardStream()}
}

func TestStream_MarginListenKeyV2First(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		t.Run(fmt.Sprintf("isolated=%v", isolated), func(t *testing.T) {
			transport := &httptesting.MockTransport{}
			stream := newMarginTestStream(transport, isolated)

			var tokenCalls, createCalls, closeCalls atomic.Int32
			transport.POST("/sapi/v1/userListenToken", func(req *http.Request) (*http.Response, error) {
				tokenCalls.Add(1)
				return httptesting.BuildResponseString(http.StatusBadRequest, migratedMarginStreamBody), nil
			})
			transport.POST("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
				createCalls.Add(1)
				// V2 is account-wide: no symbol / isIsolated parameter
				assert.Empty(t, req.URL.Query().Get("symbol"))
				assert.Empty(t, req.URL.Query().Get("isIsolated"))
				return httptesting.BuildResponseString(http.StatusOK, `{"listenKey":"v2-listen-key"}`), nil
			})
			transport.DELETE("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
				closeCalls.Add(1)
				return httptesting.BuildResponseString(http.StatusOK, `{}`), nil
			})

			ctx, cancel := context.WithCancel(context.Background())
			endpoint, err := stream.createUserDataStreamEndpoint(ctx)
			require.NoError(t, err)
			assert.Equal(t, "wss://fstream.binance.com/private/ws/v2-listen-key", endpoint)
			assert.Equal(t, int32(0), tokenCalls.Load())
			assert.Equal(t, int32(1), createCalls.Load())

			// stopping the keep-alive worker must not close the shared, account-wide listen key
			cancel()
			time.Sleep(50 * time.Millisecond)
			assert.Equal(t, int32(0), closeCalls.Load())
		})
	}
}

func TestStream_MarginListenKeyV2_FallbackToListenToken(t *testing.T) {
	transport := &httptesting.MockTransport{}
	stream := newMarginTestStream(transport, false)

	transport.POST("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusInternalServerError, `{"code":-1000,"msg":"unknown"}`), nil
	})
	transport.POST("/sapi/v1/userListenToken", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK, `{"token":"listen-token","expirationTime":1893456000000}`), nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	endpoint, err := stream.createUserDataStreamEndpoint(ctx)
	require.NoError(t, err)
	assert.Equal(t, WsSpotWebSocketURL, endpoint)
	assert.Equal(t, "listen-token", stream.listenToken)
}

func TestStream_MarginListenKeyV2_BothFail(t *testing.T) {
	transport := &httptesting.MockTransport{}
	stream := newMarginTestStream(transport, false)

	transport.POST("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusUnauthorized, `{"code":-2015,"msg":"Invalid API-key, IP, or permissions for action."}`), nil
	})
	transport.POST("/sapi/v1/userListenToken", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusBadRequest, migratedMarginStreamBody), nil
	})

	_, err := stream.createUserDataStreamEndpoint(context.Background())
	require.Error(t, err)
	assert.True(t, isBinanceErrorCode(err, -2015))
	assert.Contains(t, err.Error(), "-2015")
	assert.Contains(t, err.Error(), "-3086")
}

func TestStream_MarginListenKeyV2_EmitsAuthOnConnect(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		t.Run(fmt.Sprintf("isolated=%v", isolated), func(t *testing.T) {
			stream := newMarginTestStream(&httptesting.MockTransport{}, isolated)

			authC := make(chan struct{}, 1)
			stream.OnAuth(func() { authC <- struct{}{} })

			// connected with the V2 listen key in the URL: no listenToken to subscribe with
			stream.handleConnect()

			select {
			case <-authC:
			case <-time.After(time.Second):
				t.Fatal("auth event is not emitted for the margin listen key V2 stream")
			}
		})
	}
}

func TestStream_MarginListenKeyV2_ClearsStaleListenToken(t *testing.T) {
	transport := &httptesting.MockTransport{}
	stream := newMarginTestStream(transport, false)

	// left over from an earlier connection that fell back to the listenToken
	stream.listenToken = "stale-listen-token"
	stream.listenTokenExpiration = time.Now().Add(time.Hour)

	transport.POST("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(http.StatusOK, `{"listenKey":"v2-listen-key"}`), nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	endpoint, err := stream.createUserDataStreamEndpoint(ctx)
	require.NoError(t, err)
	assert.Equal(t, "wss://fstream.binance.com/private/ws/v2-listen-key", endpoint)
	assert.Empty(t, stream.listenToken)
	assert.True(t, stream.listenTokenExpiration.IsZero())
}
