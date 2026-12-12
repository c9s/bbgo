package adanos

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/testing/httptesting"
)

const sentimentPath = "/reddit/crypto/v1/market-sentiment"

func TestQueryMarketSentiment(t *testing.T) {
	tests := []struct {
		name        string
		from, to    string
		query       url.Values
		body        string
		assertValue func(*testing.T, *MarketSentiment)
	}{
		{
			name: "explicit window with neutral sentiment",
			from: "2026-10-01",
			to:   "2026-10-07",
			query: url.Values{
				"from": {"2026-10-01"},
				"to":   {"2026-10-07"},
			},
			body: `{"mentions":5,"buzz_score":52.4,"trend":"stable","sentiment_score":0,
				"drivers":[{"symbol":"BTC","mentions":3,"buzz_score":null,"sentiment_score":0}]}`,
			assertValue: func(t *testing.T, got *MarketSentiment) {
				require.Equal(t, 5, got.Mentions)
				require.NotNil(t, got.BuzzScore)
				require.Equal(t, 52.4, *got.BuzzScore)
				require.NotNil(t, got.Trend)
				require.Equal(t, "stable", *got.Trend)
				require.NotNil(t, got.SentimentScore)
				require.Zero(t, *got.SentimentScore)
				require.Len(t, got.Drivers, 1)
				require.Equal(t, "BTC", got.Drivers[0].Symbol)
				require.Nil(t, got.Drivers[0].BuzzScore)
				require.NotNil(t, got.Drivers[0].SentimentScore)
				require.Zero(t, *got.Drivers[0].SentimentScore)
			},
		},
		{
			name:  "default window with null sentiment",
			query: url.Values{},
			body:  `{"mentions":0,"buzz_score":null,"sentiment_score":null}`,
			assertValue: func(t *testing.T, got *MarketSentiment) {
				require.Zero(t, got.Mentions)
				require.Nil(t, got.SentimentScore)
				require.Nil(t, got.BuzzScore)
				require.Nil(t, got.Trend)
			},
		},
		{
			name:  "open-ended window with omitted sentiment",
			from:  "2026-10-01",
			query: url.Values{"from": {"2026-10-01"}},
			body:  `{"mentions":0,"buzz_score":null}`,
			assertValue: func(t *testing.T, got *MarketSentiment) {
				require.Nil(t, got.SentimentScore)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := &httptesting.MockTransport{}
			transport.GET(sentimentPath, func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "https", req.URL.Scheme)
				require.Equal(t, "api.adanos.com", req.URL.Host)
				require.Equal(t, tt.query, req.URL.Query())
				require.Equal(t, "fixture", req.Header.Get("X-API-Key"))
				return httptesting.BuildResponseString(http.StatusOK, tt.body), nil
			})
			source := New("fixture")
			source.client.Transport = transport

			got, err := source.QueryMarketSentiment(t.Context(), tt.from, tt.to)
			require.NoError(t, err)
			require.NotNil(t, got)
			tt.assertValue(t, got)
		})
	}
}

func TestQueryMarketSentimentErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"rate limit", http.StatusTooManyRequests, `{"detail":"not for logs"}`, "HTTP 429"},
		{"malformed JSON", http.StatusOK, `{"mentions":0}extra`, "decode market sentiment"},
		{"null response", http.StatusOK, "null", "empty market sentiment"},
		{"redirect", http.StatusFound, "", "HTTP 302"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transport := &httptesting.MockTransport{}
			transport.GET(sentimentPath, func(_ *http.Request) (*http.Response, error) {
				resp := httptesting.BuildResponseString(tt.status, tt.body)
				if tt.status == http.StatusFound {
					httptesting.SetHeader(resp, "Location", "https://example.test/redirect")
				}
				return resp, nil
			})
			transport.GET("/redirect", func(_ *http.Request) (*http.Response, error) {
				t.Fatal("data source followed a redirect")
				return nil, nil
			})
			source := New("fixture")
			source.client.Transport = transport

			got, err := source.QueryMarketSentiment(t.Context(), "", "")
			require.ErrorContains(t, err, tt.want)
			require.NotContains(t, err.Error(), "not for logs")
			require.Nil(t, got)
		})
	}
}

func TestQueryMarketSentimentRequiresAPIKey(t *testing.T) {
	source := New("")
	source.client.Transport = &httptesting.MockTransport{}
	got, err := source.QueryMarketSentiment(t.Context(), "", "")
	require.ErrorContains(t, err, "API key is required")
	require.Nil(t, got)
}
