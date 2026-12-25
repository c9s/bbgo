package fubonapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/c9s/requestgen"
	"golang.org/x/time/rate"
)

// RestBaseURL is the futures and options market data REST api of the broker.
const RestBaseURL = "https://api.fugle.tw/marketdata/v1.0/futopt/"

// TokenFunc returns the market data token, normally from the sidecar. refresh asks for a new token
// instead of a cached one; it is set after the api rejected the token with HTTP 401.
type TokenFunc func(ctx context.Context, refresh bool) (string, error)

var errRedirect = errors.New("market data api redirect refused")

// RestClient is the market data client. It caches the token and, on a 401, refreshes it once and
// retries the request once.
type RestClient struct {
	requestgen.BaseAPIClient
	getToken  TokenFunc
	tokenSlot chan struct{}
	token     string // accessed only while holding tokenSlot
	limiter   *rate.Limiter
}

// NewClient returns a client of the production api.
func NewClient(getToken TokenFunc) *RestClient {
	return NewClientWithBaseURL(RestBaseURL, getToken)
}

// NewClientWithBaseURL returns a client of the given base URL, e.g. a test server.
func NewClientWithBaseURL(baseURL string, getToken TokenFunc) *RestClient {
	u, err := url.Parse(baseURL)
	if err != nil {
		panic(err)
	}
	slot := make(chan struct{}, 1)
	slot <- struct{}{}
	return &RestClient{
		BaseAPIClient: requestgen.BaseAPIClient{BaseURL: u, HttpClient: &http.Client{
			Timeout: 15 * time.Second,
			// the api does not redirect, and Go would copy X-SDK-TOKEN to the redirect target
			CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
		}},
		getToken:  getToken,
		tokenSlot: slot,
		// Five requests per second, with a small burst, stays below the 400/min historical limit.
		limiter: rate.NewLimiter(rate.Every(200*time.Millisecond), 5),
	}
}

func (c *RestClient) acquire(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.tokenSlot:
		return nil
	}
}

func (c *RestClient) tokenFromSidecar(ctx context.Context, refresh bool) (string, error) {
	if c.getToken == nil {
		return "", errors.New("market data token provider is nil")
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	token, err := c.getToken(callCtx, refresh)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", errors.New("market data token provider returned an empty token")
	}
	return token, nil
}

// NewAuthenticatedRequest satisfies requestgen.AuthenticatedAPIClient.
// The token is only attached to a request under the api's base URL, and a path parameter left empty
// (the generated Do sends ":symbol" literally) is refused instead of read as "no data".
func (c *RestClient) NewAuthenticatedRequest(ctx context.Context, method, refURL string, params url.Values, payload interface{}) (*http.Request, error) {
	req, err := c.BaseAPIClient.NewRequest(ctx, method, refURL, params, payload)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != c.BaseURL.Scheme || req.URL.Host != c.BaseURL.Host || !strings.HasPrefix(req.URL.Path, c.BaseURL.Path) {
		return nil, fmt.Errorf("refusing to send the market data token to %s://%s%s", req.URL.Scheme, req.URL.Host, req.URL.Path)
	}
	if strings.Contains(req.URL.Path, "/:") {
		return nil, fmt.Errorf("missing path parameter in %s", req.URL.Path)
	}

	if err := c.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { c.tokenSlot <- struct{}{} }()
	if c.token == "" {
		token, err := c.tokenFromSidecar(ctx, false)
		if err != nil {
			return nil, fmt.Errorf("unable to get the market data token: %w", err)
		}
		c.token = token
	}
	req.Header.Set("X-SDK-TOKEN", c.token)
	return req, nil
}

// SendRequest satisfies requestgen.AuthenticatedAPIClient.
func (c *RestClient) SendRequest(req *http.Request) (*requestgen.Response, error) {
	if err := c.limiter.Wait(req.Context()); err != nil {
		return nil, err
	}
	resp, err := c.BaseAPIClient.SendRequest(req)
	redactErrorToken(err, req.Header.Get("X-SDK-TOKEN"))
	var rejected *requestgen.ErrResponse
	if !errors.As(err, &rejected) || rejected.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return resp, errors.New("cannot retry request with an unrewindable body after token rejection")
	}
	if err := c.acquire(req.Context()); err != nil {
		return resp, err
	}
	newToken := c.token
	if newToken == "" || newToken == req.Header.Get("X-SDK-TOKEN") {
		newToken, err = c.tokenFromSidecar(req.Context(), true)
		if err != nil {
			c.tokenSlot <- struct{}{}
			return resp, fmt.Errorf("unable to refresh the rejected market data token: %w", err)
		}
		if newToken == req.Header.Get("X-SDK-TOKEN") {
			c.tokenSlot <- struct{}{}
			return resp, errors.New("the refreshed market data token is the one that was rejected")
		}
		c.token = newToken
	}
	c.tokenSlot <- struct{}{}

	retry := req.Clone(req.Context())
	if req.Body != nil && req.Body != http.NoBody {
		retry.Body, err = req.GetBody()
		if err != nil {
			return resp, fmt.Errorf("rewind request body: %w", err)
		}
	}
	retry.Header.Set("X-SDK-TOKEN", newToken)
	if err := c.limiter.Wait(retry.Context()); err != nil {
		return nil, err
	}
	resp, err = c.BaseAPIClient.SendRequest(retry)
	redactErrorToken(err, newToken)
	redactErrorToken(err, req.Header.Get("X-SDK-TOKEN"))
	return resp, err
}

func redactErrorToken(err error, token string) {
	if token == "" {
		return
	}
	var response *requestgen.ErrResponse
	if errors.As(err, &response) {
		response.Body = bytes.ReplaceAll(response.Body, []byte(token), []byte("[redacted]"))
		response.Response.Body = response.Body
	}
}

// IsNotFound reports whether the api answered 404, which it does for a query without data.
func IsNotFound(err error) bool {
	var response *requestgen.ErrResponse
	return errors.As(err, &response) && response.StatusCode == http.StatusNotFound
}
