package fubonapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/testing/httptesting"
	"github.com/stretchr/testify/require"
)

const testPath = "/marketdata/v1.0/futopt/"
const oldToken = "sensitive-old-token"
const newToken = "sensitive-new-token"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(b)
}

func mockClient(t *testing.T, f roundTripFunc) *RestClient {
	t.Helper()
	c := NewClientWithBaseURL(RestBaseURL, func(ctx context.Context, refresh bool) (string, error) {
		require.False(t, refresh)
		_, hasDeadline := ctx.Deadline()
		require.True(t, hasDeadline)
		return oldToken, nil
	})
	c.HttpClient.Transport = f
	return c
}

func value(s string) fixedpoint.Value { return fixedpoint.MustNewFromString(s) }

func TestHistoricalCandles(t *testing.T) {
	body := fixture(t, "candles_regular_60.json")
	c := mockClient(t, func(req *http.Request) (*http.Response, error) {
		require.Equal(t, testPath+"historical/candles/MXF", req.URL.Path)
		require.Equal(t, "contractMonth=1%21&from=2026-12-14&session=REGULAR&sort=desc&timeframe=60&to=2026-12-18", req.URL.RawQuery)
		require.Equal(t, oldToken, req.Header.Get("X-SDK-TOKEN"))
		return httptesting.BuildResponseString(200, body), nil
	})
	got, err := c.NewGetHistoricalCandlesRequest("MXF").Timeframe(Timeframe60).
		From("2026-12-14").To("2026-12-18").Session(SessionRegular).Sort("desc").ContractMonth("1!").Do(context.Background())
	require.NoError(t, err)
	require.Len(t, got.Data, 25)
	require.Equal(t, "MXF", got.Product)
	require.Equal(t, "202701", got.Data[0].ContractMonth)
	require.Equal(t, "2026-12-18T12:45:00+08:00", got.Data[0].Date.Format(time.RFC3339))
	require.Equal(t, value("38646"), got.Data[0].Open)
	require.Equal(t, value("38783"), got.Data[0].High)
	require.Equal(t, value("38490"), got.Data[0].Low)
	require.Equal(t, value("38745"), got.Data[0].Close)
	require.Equal(t, value("17211"), got.Data[0].Volume)
}

func TestQuoteAndProducts(t *testing.T) {
	regular := fixture(t, "quote_regular.json")
	afterhours := fixture(t, "quote_afterhours.json")
	products := fixture(t, "products_future.json")
	c := mockClient(t, func(req *http.Request) (*http.Response, error) {
		require.Equal(t, oldToken, req.Header.Get("X-SDK-TOKEN"))
		switch req.URL.Path {
		case testPath + "intraday/quote/TXF1!":
			require.Empty(t, req.URL.RawQuery)
			return httptesting.BuildResponseString(200, regular), nil
		case testPath + "intraday/quote/MXF1!":
			require.Equal(t, "session=afterhours", req.URL.RawQuery)
			return httptesting.BuildResponseString(200, afterhours), nil
		case testPath + "intraday/products":
			require.Equal(t, "exchange=TAIFEX&session=REGULAR&type=FUTURE", req.URL.RawQuery)
			return httptesting.BuildResponseString(200, products), nil
		}
		t.Fatalf("unexpected path %s", req.URL.Path)
		return nil, nil
	})
	q, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
	require.NoError(t, err)
	require.Equal(t, "TXFA7", q.Symbol)
	require.Equal(t, value("71101"), q.Total.TradeVolume)
	require.NotNil(t, q.LastTrade)
	require.Equal(t, time.UnixMicro(1797572699770000), q.LastTrade.Time.Time())
	require.Equal(t, time.UnixMicro(1797572700018000), q.LastUpdated.Time())
	require.Equal(t, value("38751"), q.LastTrade.Price)
	q, err = c.NewGetQuoteRequest("MXF1!").Session("afterhours").Do(context.Background())
	require.NoError(t, err)
	require.Equal(t, "FUTURE_AH", q.Type)
	require.Equal(t, time.UnixMicro(1797627600059000), q.LastUpdated.Time())
	p, err := c.NewGetProductsRequest().ProductType("FUTURE").Session(SessionRegular).Exchange("TAIFEX").Do(context.Background())
	require.NoError(t, err)
	require.Len(t, p.Data, 4)
	require.Equal(t, "MXF", p.Data[1].Symbol)
	require.Equal(t, value("50"), p.Data[1].ContractSize)
	require.Equal(t, "TWD", p.Data[1].TradingCurrency)
}

func TestHTTPErrors(t *testing.T) {
	for _, tc := range []struct {
		status   int
		file     string
		notFound bool
	}{
		{404, "error_404.json", true}, {400, "error_400.json", false},
	} {
		body := fixture(t, tc.file)
		c := mockClient(t, func(req *http.Request) (*http.Response, error) {
			return httptesting.BuildResponseString(tc.status, body), nil
		})
		_, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
		require.Error(t, err)
		require.Equal(t, tc.notFound, IsNotFound(err))
		require.NotContains(t, err.Error(), oldToken)
	}
}

func TestRefresh(t *testing.T) {
	for _, tc := range []struct {
		name         string
		secondStatus int
		sameToken    bool
		refreshErr   error
		wantCalls    int
	}{
		{"success", 200, false, nil, 2},
		{"second 401", 401, false, nil, 2},
		{"same token", 200, true, nil, 1},
		{"refresh failure", 200, false, errors.New("sidecar unavailable"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refreshes, calls atomic.Int32
			c := NewClient(func(ctx context.Context, refresh bool) (string, error) {
				if !refresh {
					return oldToken, nil
				}
				refreshes.Add(1)
				if tc.refreshErr != nil {
					return "", tc.refreshErr
				}
				if tc.sameToken {
					return oldToken, nil
				}
				return newToken, nil
			})
			c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				n := calls.Add(1)
				if n == 1 {
					require.Equal(t, oldToken, req.Header.Get("X-SDK-TOKEN"))
					return httptesting.BuildResponseString(401, `{}`), nil
				}
				if tc.refreshErr != nil {
					require.Equal(t, oldToken, req.Header.Get("X-SDK-TOKEN"))
					return httptesting.BuildResponseString(200, `{}`), nil
				}
				require.Equal(t, newToken, req.Header.Get("X-SDK-TOKEN"))
				return httptesting.BuildResponseString(tc.secondStatus, `{}`), nil
			})
			_, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
			if tc.secondStatus == 401 || tc.sameToken || tc.refreshErr != nil {
				require.Error(t, err)
				require.NotContains(t, err.Error(), oldToken)
				require.NotContains(t, err.Error(), newToken)
			} else {
				require.NoError(t, err)
			}
			if tc.refreshErr != nil {
				require.ErrorIs(t, err, tc.refreshErr)
			}
			require.EqualValues(t, 1, refreshes.Load())
			require.EqualValues(t, tc.wantCalls, calls.Load())
			if tc.refreshErr != nil {
				_, err = c.NewGetQuoteRequest("TXF1!").Do(context.Background())
				require.NoError(t, err)
				require.EqualValues(t, 1, refreshes.Load())
			}
		})
	}
}

func TestConcurrentRefresh(t *testing.T) {
	var refreshes atomic.Int32
	var rejected atomic.Int32
	allRejected := make(chan struct{})
	c := NewClient(func(ctx context.Context, refresh bool) (string, error) {
		if refresh {
			refreshes.Add(1)
			return newToken, nil
		}
		return oldToken, nil
	})
	c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.Header.Get("X-SDK-TOKEN") {
		case oldToken:
			if rejected.Add(1) == 5 {
				close(allRejected)
			}
			<-allRejected
			return httptesting.BuildResponseString(401, `{}`), nil
		case newToken:
			return httptesting.BuildResponseString(200, `{}`), nil
		default:
			return nil, errors.New("unexpected token")
		}
	})
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 5, rejected.Load())
	require.EqualValues(t, 1, refreshes.Load())
}

func TestCancelledTokenWaiter(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	c := NewClient(func(ctx context.Context, refresh bool) (string, error) {
		close(entered)
		<-release
		return oldToken, nil
	})
	c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(200, `{}`), nil
	})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = c.NewGetQuoteRequest("TXF1!").Do(context.Background()) }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_, err := c.NewAuthenticatedRequest(ctx, http.MethodGet, "intraday/quote/TXF1!", nil, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), 100*time.Millisecond)
	close(release)
	<-done
}

func TestNoTokenInError(t *testing.T) {
	c := NewClient(func(ctx context.Context, refresh bool) (string, error) { return oldToken, nil })
	c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return httptesting.BuildResponseString(400, `{"message":"`+oldToken+`"}`), nil
	})
	_, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
	require.Error(t, err)
	require.False(t, strings.Contains(err.Error(), oldToken))
}

func TestTokenErrorNamesTheCause(t *testing.T) {
	c := NewClient(func(ctx context.Context, refresh bool) (string, error) {
		return "", errors.New("FUBON_SIDECAR_SOCKET is not set")
	})
	c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatal("no request without a token")
		return nil, nil
	})
	_, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
	require.ErrorContains(t, err, "FUBON_SIDECAR_SOCKET is not set")
}

func TestMicrosecondTimeNull(t *testing.T) {
	var q Quote
	require.NoError(t, json.Unmarshal([]byte(`{"lastUpdated":null}`), &q))
	require.True(t, q.LastUpdated.Time().IsZero())
}

func TestNoRedirect(t *testing.T) {
	var hosts []string
	c := NewClient(func(ctx context.Context, refresh bool) (string, error) { return oldToken, nil })
	c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		hosts = append(hosts, req.URL.Host)
		resp := httptesting.BuildResponseString(302, ``)
		resp.Header = http.Header{"Location": {"https://example.com/steal"}}
		return resp, nil
	})
	_, err := c.NewGetQuoteRequest("TXF1!").Do(context.Background())
	require.ErrorIs(t, err, errRedirect)
	require.Equal(t, []string{"api.fugle.tw"}, hosts)
}

func TestMicrosecondTimeNullClears(t *testing.T) {
	q := Quote{LastUpdated: MicrosecondTime(time.Now())}
	require.NoError(t, json.Unmarshal([]byte(`{"lastUpdated":null}`), &q))
	require.True(t, q.LastUpdated.Time().IsZero())
}

func TestRequestGuards(t *testing.T) {
	c := NewClient(func(ctx context.Context, refresh bool) (string, error) { return oldToken, nil })
	c.HttpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected request to %s", req.URL)
		return nil, nil
	})

	_, err := c.NewAuthenticatedRequest(context.Background(), http.MethodGet, "https://example.com/x", nil, nil)
	require.ErrorContains(t, err, "refusing to send the market data token")

	_, err = c.NewGetQuoteRequest("../../../../x").Do(context.Background())
	require.ErrorContains(t, err, "refusing to send the market data token")

	_, err = c.NewGetQuoteRequest("").Do(context.Background())
	require.ErrorContains(t, err, "missing path parameter")
	require.False(t, IsNotFound(err))

	_, err = c.NewGetHistoricalCandlesRequest("").Timeframe(Timeframe1).Do(context.Background())
	require.ErrorContains(t, err, "missing path parameter")
}
