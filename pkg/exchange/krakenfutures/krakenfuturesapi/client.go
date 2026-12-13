package krakenfuturesapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/c9s/requestgen"
	"github.com/pkg/errors"
	"golang.org/x/time/rate"
)

const defaultHTTPTimeout = 15 * time.Second

// RestBaseURL is the production Derivatives REST host, DemoRestBaseURL the self-service demo
// environment, which serves the same api.
// See https://docs.kraken.com/exchange/guides/futures/introduction
const (
	RestBaseURL     = "https://futures.kraken.com"
	DemoRestBaseURL = "https://demo-futures.kraken.com"
)

// PublicWebSocketURL and PrivateWebSocketURL are the Unified WebSocket endpoints, which serve
// Derivatives today (Spot is planned for Q1 2027). The Derivatives WebSocket v1 is removed on
// 2027-03-01 and is not used.
//
// The private endpoint is authenticated with a token minted by the **Spot** REST api
// (GetWebSocketsToken) with a Kraken api key: Derivatives api keys do not work there.
const (
	PublicWebSocketURL  = "wss://uws.kraken.com/v2/public"
	PrivateWebSocketURL = "wss://uws.kraken.com/v2/private"
)

// The three REST path families. Each has its own rate limit pool.
const (
	derivativesPathPrefix = "/derivatives/api/v3/"
	historyPathPrefix     = "/api/history/v3/"
	chartsPathPrefix      = "/api/charts/v1/"
)

var (
	errNoApiKey    = errors.New("empty api key")
	errNoApiSecret = errors.New("empty api secret")
)

type RestClient struct {
	requestgen.BaseAPIClient

	key string

	// secret is the base64-decoded api secret, the HMAC-SHA512 key.
	secret []byte

	nonce nonceGenerator

	// derivativesLimiter models the cost budget of /derivatives (500 points per 10 seconds),
	// historyLimiter the token pool of /api/history (100 tokens refilled at 100 per 10
	// minutes). See endpointCost.
	derivativesLimiter *rate.Limiter
	historyLimiter     *rate.Limiter
}

// NewClient returns a client of the production api.
func NewClient() *RestClient {
	return NewClientWithBaseURL(RestBaseURL)
}

// NewClientWithBaseURL returns a client of the given host, e.g. DemoRestBaseURL.
func NewClientWithBaseURL(baseURL string) *RestClient {
	u, err := url.Parse(baseURL)
	if err != nil {
		panic(err)
	}

	return &RestClient{
		BaseAPIClient: requestgen.BaseAPIClient{
			BaseURL: u,
			// a dedicated http.Client, so that swapping the transport in the tests does not
			// leak into the rest of the process
			HttpClient: &http.Client{
				Timeout: defaultHTTPTimeout,
			},
		},
		derivativesLimiter: rate.NewLimiter(rate.Limit(50), 500),
		historyLimiter:     rate.NewLimiter(rate.Every(6*time.Second), 100),
	}
}

// Auth configures the Derivatives api credentials. secret is the base64 encoded private key as
// issued by Kraken. Derivatives keys are created in the Derivatives account settings, apart
// from the Spot keys.
func (c *RestClient) Auth(key, secret string) error {
	key = strings.TrimSpace(key)
	if len(key) == 0 {
		return errNoApiKey
	}

	secret = strings.TrimSpace(secret)
	if len(secret) == 0 {
		return errNoApiSecret
	}

	decoded, err := decodeSecret(secret)
	if err != nil {
		return errors.Wrap(err, "unable to base64 decode the api secret")
	}

	c.key = key
	c.secret = decoded
	return nil
}

// decodeSecret base64-decodes the api secret, with or without the trailing padding: the example
// secret of the Derivatives REST guide has none.
func decodeSecret(secret string) ([]byte, error) {
	// pragma: allowlist nextline secret
	decoded, err := base64.StdEncoding.DecodeString(secret)
	if err == nil {
		return decoded, nil
	}

	if raw, rawErr := base64.RawStdEncoding.DecodeString(strings.TrimRight(secret, "=")); rawErr == nil {
		return raw, nil
	}

	return nil, err
}

// endpointCost returns the limiter of a private call and its cost, from
// https://docs.kraken.com/exchange/guides/futures/ratelimits
func (c *RestClient) endpointCost(method, path string) (*rate.Limiter, int) {
	switch {
	case strings.HasPrefix(path, historyPathPrefix):
		return c.historyLimiter, 1

	case strings.HasPrefix(path, derivativesPathPrefix):
		switch strings.TrimPrefix(path, derivativesPathPrefix) {
		case "sendorder", "editorder", "cancelorder":
			return c.derivativesLimiter, 10
		case "cancelallorders", "cancelallordersafter":
			return c.derivativesLimiter, 25
		case "orders/status":
			return c.derivativesLimiter, 1
		case "leveragepreferences", "pnlpreferences":
			if method == http.MethodPut {
				return c.derivativesLimiter, 10
			}
			return c.derivativesLimiter, 2
		}

		// accounts, openpositions, openorders, fills (without lastFillTime): 2
		return c.derivativesLimiter, 2
	}

	return nil, 0
}

// NewAuthenticatedRequest satisfies requestgen.AuthenticatedAPIClient.
//
// The parameters of a GET go in the query string; those of a POST or PUT go in a form encoded
// body. Authent signs postData, the url-encoded parameters exactly as sent (the decoded form
// was phased out on 2025-10-01), so the encoding is done here, once.
func (c *RestClient) NewAuthenticatedRequest(
	ctx context.Context, method, refURL string, params url.Values, payload interface{},
) (*http.Request, error) {
	if len(c.key) == 0 {
		return nil, errNoApiKey
	}

	if len(c.secret) == 0 {
		return nil, errNoApiSecret
	}

	if limiter, cost := c.endpointCost(method, refURL); limiter != nil {
		if err := limiter.WaitN(ctx, cost); err != nil {
			return nil, fmt.Errorf("krakenfuturesapi: rate limiter wait error: %w", err)
		}
	}

	form, err := encodeForm(payload)
	if err != nil {
		return nil, err
	}

	query := encodeValues(params)
	body := encodeValues(form)

	rel := &url.URL{Path: refURL, RawQuery: query}
	u := c.BaseURL.ResolveReference(rel)

	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, err
	}

	nonce := strconv.FormatUint(c.nonce.Next(), 10)
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("APIKey", c.key)
	req.Header.Set("Nonce", nonce)
	req.Header.Set("Authent", sign(c.secret, query+body, nonce, signingPath(refURL)))
	return req, nil
}

// signingPath returns the endpointPath that Authent covers: the request path without the
// /derivatives prefix, e.g. /api/v3/openpositions for /derivatives/api/v3/openpositions. The
// history paths are signed as they are.
func signingPath(path string) string {
	return strings.TrimPrefix(path, "/derivatives")
}

// sign computes the Authent header value:
//
//	base64(HMAC-SHA512(base64decode(secret), SHA256(postData + nonce + endpointPath)))
func sign(secret []byte, postData, nonce, endpointPath string) string {
	sha := sha256.New()
	sha.Write([]byte(postData))
	sha.Write([]byte(nonce))
	sha.Write([]byte(endpointPath))

	mac := hmac.New(sha512.New, secret)
	mac.Write(sha.Sum(nil))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// encodeValues encodes the values sorted by key, as url.Values.Encode does, but with %20 for a
// space: the encoding is what is signed, so it only has to be the one sent.
func encodeValues(values url.Values) string {
	if len(values) == 0 {
		return ""
	}

	return strings.ReplaceAll(values.Encode(), "+", "%20")
}

// encodeForm converts the parameter map requestgen builds for a POST or PUT into form values.
// A slice becomes a repeated key, e.g. orderIds=a&orderIds=b.
func encodeForm(payload interface{}) (url.Values, error) {
	values := url.Values{}

	switch p := payload.(type) {
	case nil:
		return values, nil

	case map[string]interface{}:
		keys := make([]string, 0, len(p))
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		for _, k := range keys {
			switch v := p[k].(type) {
			case []string:
				for _, s := range v {
					values.Add(k, s)
				}
			case fmt.Stringer:
				values.Set(k, v.String())
			case string:
				values.Set(k, v)
			case bool:
				values.Set(k, strconv.FormatBool(v))
			case int:
				values.Set(k, strconv.Itoa(v))
			case int64:
				values.Set(k, strconv.FormatInt(v, 10))
			default:
				values.Set(k, fmt.Sprint(v))
			}
		}

		return values, nil
	}

	return nil, fmt.Errorf("krakenfuturesapi: unsupported payload type %T", payload)
}

// nonceGenerator issues strictly increasing nonces, the unix time in milliseconds bumped by one
// on collision. The Nonce header is optional and tolerated out of order "for a brief period of
// time", but an increasing one never trips nonceBelowThreshold / nonceDuplicate.
type nonceGenerator struct {
	mu   sync.Mutex
	last uint64
}

func (g *nonceGenerator) Next() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	n := uint64(time.Now().UnixMilli())
	if n <= g.last {
		n = g.last + 1
	}

	g.last = n
	return n
}

// APIResponse is the envelope every /derivatives response embeds:
//
//	{"result": "success", "serverTime": "2016-02-25T09:45:53.818Z", ...}
//	{"result": "error", "serverTime": "...", "error": "apiLimitExceeded"}
//
// A "success" only means the request was received and assessed: whether an order was placed
// is in its own status field, see SendStatus.
type APIResponse struct {
	Result     string   `json:"result"`
	ServerTime string   `json:"serverTime"`
	Error      string   `json:"error,omitempty"`
	Errors     []string `json:"errors,omitempty"`
}

// Validate returns an error unless the result is "success". It is promoted to every response
// type embedding APIResponse, and called by the requestgen generated code.
func (r APIResponse) Validate() error {
	if r.Result == "success" {
		return nil
	}

	if r.Result == "" && r.Error == "" && len(r.Errors) == 0 {
		// the history and charts responses carry no envelope
		return nil
	}

	return &APIError{Code: r.Error, Errors: r.Errors}
}

// APIError is a response whose result is "error".
type APIError struct {
	Code   string
	Errors []string
}

func (e *APIError) Error() string {
	msg := "kraken futures api error: " + e.Code
	if len(e.Errors) > 0 {
		msg += " (" + strings.Join(e.Errors, ", ") + ")"
	}
	return msg
}

// The error codes of the envelope, see the spec's error enum.
const (
	ErrAPILimitExceeded    = "apiLimitExceeded"
	ErrAuthenticationError = "authenticationError"
	ErrNonceBelowThreshold = "nonceBelowThreshold"
	ErrNonceDuplicate      = "nonceDuplicate"
	ErrInsufficientFunds   = "insufficientFunds"
	ErrNotFound            = "notFound"
)
