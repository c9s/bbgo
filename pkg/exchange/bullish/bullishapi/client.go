package bullishapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/c9s/requestgen"
)

const defaultHTTPTimeout = 15 * time.Second

// The production and sandbox ("simnext") hosts. Request paths carry the /trading-api prefix,
// because the signatures cover it.
// See https://docs.exchange.bullish.com/websocket/servers/server
const (
	RestBaseURL        = "https://api.exchange.bullish.com"
	SandboxRestBaseURL = "https://api.simnext.bullish-test.com"

	WebSocketBaseURL        = "wss://api.exchange.bullish.com"
	SandboxWebSocketBaseURL = "wss://api.simnext.bullish-test.com"
)

// The WebSocket paths, one per data kind.
const (
	WebSocketOrderBookPath   = "/trading-api/v1/market-data/orderbook"
	WebSocketTradesPath      = "/trading-api/v1/market-data/trades"
	WebSocketTickPath        = "/trading-api/v1/market-data/tick"
	WebSocketPrivateDataPath = "/trading-api/v1/private-data"
)

const hmacLoginPath = "/trading-api/v1/users/hmac/login"

// sessionLifetime is how long a session is used before logging in again. A JWT is valid for
// 24 hours; renewing an hour early keeps a long request or a stream reconnect from racing the
// expiry.
const sessionLifetime = 23 * time.Hour

var (
	errNoApiKey    = errors.New("bullishapi: empty api key")
	errNoApiSecret = errors.New("bullishapi: empty api secret")
)

// Session is a logged in session: the JWT sent as the bearer token, and the authorizer that
// comes with it.
type Session struct {
	Token      string `json:"token"`
	Authorizer string `json:"authorizer"`
}

type RestClient struct {
	requestgen.BaseAPIClient

	key    string
	secret []byte

	// rateLimitToken is the BX-RATELIMIT-TOKEN of the trading account, which raises the rate
	// limit of accounts on a higher tier.
	rateLimitToken string

	nonce      nonceGenerator
	loginNonce nonceGenerator

	// now is the clock, replaceable in tests
	now func() time.Time

	// sessionMu serializes the logins
	sessionMu        sync.Mutex
	session          *Session
	sessionExpiresAt time.Time
}

func NewClient() *RestClient {
	return newClient(RestBaseURL)
}

// NewSandboxClient returns a client of the simnext sandbox, which needs a sandbox api key.
func NewSandboxClient() *RestClient {
	return newClient(SandboxRestBaseURL)
}

func newClient(baseURL string) *RestClient {
	u, err := url.Parse(baseURL)
	if err != nil {
		panic(err)
	}

	return &RestClient{
		BaseAPIClient: requestgen.BaseAPIClient{
			BaseURL: u,

			// a dedicated http.Client instead of http.DefaultClient, so that swapping the
			// transport in tests does not leak into the rest of the process
			HttpClient: &http.Client{
				Timeout: defaultHTTPTimeout,
			},
		},
		now: time.Now,
	}
}

// Auth configures an HMAC api key: the public key and the secret, as issued.
func (c *RestClient) Auth(key, secret string) error {
	key = strings.TrimSpace(key)
	if len(key) == 0 {
		return errNoApiKey
	}

	secret = strings.TrimSpace(secret)
	if len(secret) == 0 {
		return errNoApiSecret
	}

	c.key = key
	// pragma: allowlist nextline secret
	c.secret = []byte(secret)
	return nil
}

// SetRateLimitToken sets the rateLimitToken of the trading account, sent as BX-RATELIMIT-TOKEN.
func (c *RestClient) SetRateLimitToken(token string) {
	c.rateLimitToken = token
}

// Session returns the current session, logging in when there is none or it is about to
// expire. The stream uses its token to authenticate the private WebSocket.
func (c *RestClient) Session(ctx context.Context) (*Session, error) {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()

	if c.session != nil && c.now().Before(c.sessionExpiresAt) {
		return c.session, nil
	}

	session, err := c.login(ctx)
	if err != nil {
		return nil, err
	}

	c.session = session
	c.sessionExpiresAt = c.now().Add(sessionLifetime)
	return session, nil
}

// InvalidateSession drops the current session, so the next private request logs in again.
func (c *RestClient) InvalidateSession() {
	c.sessionMu.Lock()
	c.session = nil
	c.sessionMu.Unlock()
}

// login performs the HMAC login.
// See https://docs.exchange.bullish.com/rest/authentication#hmac-api-key
func (c *RestClient) login(ctx context.Context) (*Session, error) {
	if len(c.key) == 0 {
		return nil, errNoApiKey
	}

	if len(c.secret) == 0 {
		return nil, errNoApiSecret
	}

	now := c.now()
	timestamp := strconv.FormatInt(now.UnixMilli(), 10)
	// the official samples use epoch seconds for the login nonce
	nonce := strconv.FormatUint(c.loginNonce.Next(clockValue(now.Unix())), 10)

	req, err := c.NewRequest(ctx, http.MethodGet, hmacLoginPath, nil, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("BX-PUBLIC-KEY", c.key)
	req.Header.Set("BX-TIMESTAMP", timestamp)
	req.Header.Set("BX-NONCE", nonce)
	req.Header.Set("BX-SIGNATURE", signLogin(c.secret, timestamp, nonce, http.MethodGet, hmacLoginPath))

	resp, err := c.sendRequest(req)
	if err != nil {
		return nil, fmt.Errorf("bullishapi: login failed: %w", err)
	}

	var session Session
	if err := json.Unmarshal(resp.Body, &session); err != nil {
		return nil, fmt.Errorf("bullishapi: unable to decode the login response: %w", err)
	}

	if session.Token == "" {
		return nil, fmt.Errorf("bullishapi: the login response has no token: %s", resp.Body)
	}

	return &session, nil
}

// NewAuthenticatedRequest satisfies requestgen.AuthenticatedAPIClient.
//
// Every private request carries the session JWT. A request that is not a GET is a command (an
// order, a cancel), which is signed on top: the body is serialized here, once, so that the bytes
// sent are the bytes signed.
func (c *RestClient) NewAuthenticatedRequest(
	ctx context.Context, method, refURL string, params url.Values, payload interface{},
) (*http.Request, error) {
	session, err := c.Session(ctx)
	if err != nil {
		return nil, err
	}

	var body []byte
	if method != http.MethodGet {
		body, err = castPayload(payload)
		if err != nil {
			return nil, err
		}
	}

	req, err := c.NewRequest(ctx, method, refURL, params, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+session.Token)
	if c.rateLimitToken != "" {
		req.Header.Set("BX-RATELIMIT-TOKEN", c.rateLimitToken)
	}

	if method != http.MethodGet {
		now := c.now()
		timestamp := strconv.FormatInt(now.UnixMilli(), 10)
		nonce := strconv.FormatUint(c.nonce.Next(clockValue(now.UnixMicro())), 10)

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("BX-TIMESTAMP", timestamp)
		req.Header.Set("BX-NONCE", nonce)
		req.Header.Set("BX-SIGNATURE", signCommand(c.secret, timestamp, nonce, method, req.URL.Path, body))

		// commands are sent concurrently and may arrive out of order; accept any unused nonce
		// within the window instead of only increasing ones
		req.Header.Set("BX-NONCE-WINDOW-ENABLED", "true")
	}

	return req, nil
}

// SendRequest sends the request and turns a failure into an *APIError. A 401 also drops the
// session, so that the next request logs in again.
func (c *RestClient) SendRequest(req *http.Request) (*requestgen.Response, error) {
	resp, err := c.sendRequest(req)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized && req.Header.Get("Authorization") != "" {
			c.InvalidateSession()
		}
	}

	return resp, err
}

func (c *RestClient) sendRequest(req *http.Request) (*requestgen.Response, error) {
	resp, err := c.BaseAPIClient.SendRequest(req)
	if err != nil {
		var errResp *requestgen.ErrResponse
		if errors.As(err, &errResp) && errResp.Response != nil {
			return resp, newAPIError(errResp.StatusCode, errResp.Body)
		}

		return resp, err
	}

	return resp, nil
}

// castPayload serializes the request parameters into the JSON body, without spaces, which is
// what the signature is computed over.
func castPayload(payload interface{}) ([]byte, error) {
	switch p := payload.(type) {
	case nil:
		return nil, nil
	case []byte:
		return p, nil
	case string:
		return []byte(p), nil
	default:
		return json.Marshal(p)
	}
}

// signLogin signs the HMAC login request: the hex HMAC-SHA256 of
// timestamp + nonce + method + path.
func signLogin(secret []byte, timestamp, nonce, method, path string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp + nonce + method + path))
	return hex.EncodeToString(mac.Sum(nil))
}

// signCommand signs a command: the hex HMAC-SHA256 of the hex SHA-256 digest of
// timestamp + nonce + method + path + body.
//
// It differs from the login signature, which HMACs the message itself. The docs only describe
// this one; the official samples show both.
func signCommand(secret []byte, timestamp, nonce, method, path string, body []byte) string {
	digest := sha256.Sum256(append([]byte(timestamp+nonce+method+path), body...))
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(hex.EncodeToString(digest[:])))
	return hex.EncodeToString(mac.Sum(nil))
}

// clockValue converts an epoch value into a nonce base; a clock before 1970 counts as zero.
func clockValue(v int64) uint64 {
	if v < 0 {
		return 0
	}

	return uint64(v)
}

// nonceGenerator returns increasing nonces that follow a clock value (epoch microseconds for
// commands, seconds for the login), so that they stay within the nonce range of the day and
// keep increasing across restarts.
type nonceGenerator struct {
	mu   sync.Mutex
	last uint64
}

func (g *nonceGenerator) Next(clock uint64) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	if clock <= g.last {
		clock = g.last + 1
	}

	g.last = clock
	return clock
}

// APIError is a failed request: the HTTP status and the error body, when there is one.
//
// Most errors have the shape {"errorCode", "errorCodeName", "message"}; the parameter errors
// of the market data endpoints are {"type", "message"} instead, and some failures have no body.
type APIError struct {
	StatusCode    int
	ErrorCode     int64
	ErrorCodeName string
	Type          string
	Message       string
	Body          []byte
}

func newAPIError(statusCode int, body []byte) *APIError {
	e := &APIError{StatusCode: statusCode, Body: body}

	var payload struct {
		ErrorCode     json.Number `json:"errorCode"`
		ErrorCodeName string      `json:"errorCodeName"`
		Type          string      `json:"type"`
		Message       string      `json:"message"`
	}

	if json.Unmarshal(body, &payload) == nil {
		e.ErrorCode, _ = payload.ErrorCode.Int64()
		e.ErrorCodeName = payload.ErrorCodeName
		e.Type = payload.Type
		e.Message = payload.Message
	}

	return e
}

func (e *APIError) Error() string {
	switch {
	case e.ErrorCodeName != "":
		return fmt.Sprintf("bullish api error: status %d, %s (%d): %s", e.StatusCode, e.ErrorCodeName, e.ErrorCode, e.Message)
	case e.Type != "" || e.Message != "":
		return fmt.Sprintf("bullish api error: status %d, %s: %s", e.StatusCode, e.Type, e.Message)
	case len(e.Body) > 0:
		return fmt.Sprintf("bullish api error: status %d: %s", e.StatusCode, e.Body)
	default:
		return fmt.Sprintf("bullish api error: status %d", e.StatusCode)
	}
}

// Error codes the adapter reacts to.
// See https://docs.exchange.bullish.com/rest/general/error-rejection-codes
const (
	ErrorCodeRateLimitExceeded       = 96000
	ErrorCodeGlobalRateLimitExceeded = 96001
)
