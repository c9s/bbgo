package binanceapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

func newMarginListenKeyV2TestClient() (*RestClient, *httptesting.MockTransport) {
	transport := &httptesting.MockTransport{}
	client := NewClient("https://api.binance.test")
	client.Auth("test-key", "test-secret", nil)
	client.HttpClient = &http.Client{Transport: transport}
	return client, transport
}

func TestCreateMarginListenKeyV2Request(t *testing.T) {
	client, transport := newMarginListenKeyV2TestClient()
	transport.POST("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "test-key", req.Header.Get("X-MBX-APIKEY"))
		return httptesting.BuildResponseString(http.StatusOK, `{"listenKey":"T3ee22BIYuWqmvne0HNq2A2WsFlEtLhvWCtItw6ffhhdmjifQ2tRbuKkTHhr"}`), nil
	})

	resp, err := client.NewCreateMarginListenKeyV2Request().Do(context.Background())
	require.NoError(t, err)
	require.Equal(t, "T3ee22BIYuWqmvne0HNq2A2WsFlEtLhvWCtItw6ffhhdmjifQ2tRbuKkTHhr", resp.ListenKey)
}

func TestKeepaliveAndCloseMarginListenKeyV2Request(t *testing.T) {
	for _, body := range []string{"", "{}"} {
		t.Run("body="+body, func(t *testing.T) {
			client, transport := newMarginListenKeyV2TestClient()
			var keepalive, closed bool
			transport.PUT("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "test-key", req.Header.Get("X-MBX-APIKEY"))
				keepalive = true
				return httptesting.BuildResponseString(http.StatusOK, body), nil
			})
			transport.DELETE("/sapi/v2/margin/listen-key", func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "test-key", req.Header.Get("X-MBX-APIKEY"))
				closed = true
				return httptesting.BuildResponseString(http.StatusOK, body), nil
			})

			_, err := client.NewKeepaliveMarginListenKeyV2Request().Do(context.Background())
			require.NoError(t, err)
			_, err = client.NewCloseMarginListenKeyV2Request().Do(context.Background())
			require.NoError(t, err)
			require.True(t, keepalive)
			require.True(t, closed)
		})
	}
}
