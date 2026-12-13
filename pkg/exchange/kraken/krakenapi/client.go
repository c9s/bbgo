package krakenapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/c9s/requestgen"
	"github.com/pkg/errors"
	"golang.org/x/time/rate"
)

const defaultHTTPTimeout = 15 * time.Second

// RestBaseURL is the production Spot REST endpoint.
// See https://docs.kraken.com/api-reference
const RestBaseURL = "https://api.kraken.com"

// PublicWebSocketURL and PrivateWebSocketURL are the Spot WebSocket v2 endpoints. They are
// defined here so that all the endpoint constants stay in one place.
const (
	PublicWebSocketURL  = "wss://ws.kraken.com/v2"
	PrivateWebSocketURL = "wss://ws-auth.kraken.com/v2"
)

// privatePathPrefix is the part of the URL the API-Sign signature covers.
// From the docs: "The URI path used for API-Sign should be the part starting with "/0/private"".
const privatePathPrefix = "/0/private/"

var (
	errNoApiKey    = errors.New("empty api key")
	errNoApiSecret = errors.New("empty api secret")
)

var parsedBaseURL *url.URL

func init() {
	u, err := url.Parse(RestBaseURL)
	if err != nil {
		panic(err)
	}

	parsedBaseURL = u
}

type RestClient struct {
	requestgen.BaseAPIClient

	key string

	// secret is the base64-decoded api secret, the HMAC-SHA512 key.
	secret []byte

	nonce nonceGenerator

	// callCounter models the REST "call counter" of the api key, see callCost.
	callCounter *rate.Limiter
}

func NewClient() *RestClient {
	return &RestClient{
		BaseAPIClient: requestgen.BaseAPIClient{
			BaseURL: parsedBaseURL,

			// use a dedicated http.Client instead of http.DefaultClient, so that swapping the
			// transport (for example in the http record/replay tests) does not leak into the
			// rest of the process.
			HttpClient: &http.Client{
				Timeout: defaultHTTPTimeout,
			},
		},
		callCounter: newCallCounter(CallCounterStarter),
	}
}

// Auth configures the api credentials. secret is the base64 encoded private key as issued by
// Kraken.
//
// Auth returns an error, unlike the Auth of most exchanges in bbgo: the secret has to be
// base64-decodable, and failing early is far easier to debug than the "EAPI:Invalid key"
// rejections that would follow.
func (c *RestClient) Auth(key, secret string) error {
	key = strings.TrimSpace(key)
	if len(key) == 0 {
		return errNoApiKey
	}

	secret = strings.TrimSpace(secret)
	if len(secret) == 0 {
		return errNoApiSecret
	}

	// pragma: allowlist nextline secret
	decoded, err := base64.StdEncoding.DecodeString(secret)
	if err != nil {
		return errors.Wrap(err, "unable to base64 decode the api secret")
	}

	c.key = key
	c.secret = decoded
	return nil
}

// CallCounterTier is the verification tier of the account, which decides the size and the
// decay rate of the REST call counter.
type CallCounterTier struct {
	Max   int
	Decay float64 // per second
}

// The REST call counter tiers, from https://docs.kraken.com/exchange/guides/rest/ratelimits.md
var (
	CallCounterStarter      = CallCounterTier{Max: 15, Decay: 0.33}
	CallCounterIntermediate = CallCounterTier{Max: 20, Decay: 0.5}
	CallCounterPro          = CallCounterTier{Max: 20, Decay: 1}
)

func newCallCounter(tier CallCounterTier) *rate.Limiter {
	return rate.NewLimiter(rate.Limit(tier.Decay), tier.Max)
}

// SetCallCounterTier sets the REST call counter limiter to the tier of the account. The default
// is the Starter tier, the most conservative one.
func (c *RestClient) SetCallCounterTier(tier CallCounterTier) {
	c.callCounter = newCallCounter(tier)
}

// callCost returns how much a private call adds to the REST call counter.
//
// From the docs: "Ledger/trade history calls increase the counter by 2. All other API calls
// increase this counter by 1 (except AddOrder, CancelOrder which operate on a different
// limiter)". The order calls are limited by the per-pair rate counter of the matching engine
// instead, which depends on the order lifetime and is not modelled here.
func callCost(path string) int {
	switch strings.TrimPrefix(path, privatePathPrefix) {
	case "AddOrder", "AddOrderBatch", "AmendOrder", "EditOrder",
		"CancelOrder", "CancelOrderBatch", "CancelAll", "CancelAllOrdersAfter":
		return 0

	case "TradesHistory", "QueryTrades", "Ledgers", "QueryLedgers":
		return 2
	}

	return 1
}

// NewAuthenticatedRequest satisfies requestgen.AuthenticatedAPIClient.
//
// Every private endpoint is a POST to /0/private/<Name> with a JSON body. The nonce is a body
// field, so the body is serialized here, once, and the exact bytes that are sent are the bytes
// that are signed.
func (c *RestClient) NewAuthenticatedRequest(
	ctx context.Context, method, refURL string, params url.Values, payload interface{},
) (*http.Request, error) {
	if len(c.key) == 0 {
		return nil, errNoApiKey
	}

	if len(c.secret) == 0 {
		return nil, errNoApiSecret
	}

	if !strings.HasPrefix(refURL, privatePathPrefix) {
		return nil, fmt.Errorf("krakenapi: authenticated request path %q does not start with %s", refURL, privatePathPrefix)
	}

	if cost := callCost(refURL); cost > 0 && c.callCounter != nil {
		if err := c.callCounter.WaitN(ctx, cost); err != nil {
			return nil, fmt.Errorf("krakenapi: call counter rate limiter wait error: %w", err)
		}
	}

	nonce := c.nonce.Next()
	body, err := buildPayload(payload, nonce)
	if err != nil {
		return nil, err
	}

	signature := sign(c.secret, refURL, nonce, body)

	req, err := c.BaseAPIClient.NewRequest(ctx, method, refURL, params, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("API-Key", c.key)
	req.Header.Set("API-Sign", signature)
	return req, nil
}

// buildPayload serializes the request parameters together with the nonce into the JSON body.
func buildPayload(payload interface{}, nonce uint64) ([]byte, error) {
	fields := map[string]interface{}{}

	switch p := payload.(type) {
	case nil:
	case map[string]interface{}:
		for k, v := range p {
			fields[k] = v
		}
	default:
		return nil, fmt.Errorf("krakenapi: unsupported payload type %T", payload)
	}

	fields["nonce"] = nonce
	return json.Marshal(fields)
}

// sign computes the API-Sign header value:
//
//	HMAC-SHA512 of (URI path + SHA256(nonce + POST data)) and base64 decoded secret API key
//
// body is the POST data exactly as sent, including the nonce field itself.
func sign(secret []byte, path string, nonce uint64, body []byte) string {
	sha := sha256.New()
	sha.Write([]byte(strconv.FormatUint(nonce, 10)))
	sha.Write(body)

	mac := hmac.New(sha512.New, secret)
	mac.Write([]byte(path))
	mac.Write(sha.Sum(nil))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// nonceGenerator issues strictly increasing nonces.
//
// From the docs: "an always increasing, unsigned 64-bit integer for each request that is made
// with a particular API key", and the nonce of an api key can never be reset to a lower value.
// It is based on the unix time in milliseconds, and bumped by one when two requests fall into
// the same millisecond, so concurrent requests on one client never reuse a nonce.
//
// Requests from two clients (two processes) sharing one api key can still race each other; give
// each process its own api key.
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

// APIResponse is the envelope of every Spot REST response:
//
//	{"error": ["EGeneral:Invalid arguments"], "result": {...}}
type APIResponse struct {
	Error  []string        `json:"error"`
	Result json.RawMessage `json:"result"`
}

// Validate returns an error when the response carries an error message.
//
// The error array can also hold warnings, which are prefixed with "W" instead of "E", e.g.
// "WGeneral:...". A warning does not fail the request.
func (r APIResponse) Validate() error {
	var errs []string
	for _, e := range r.Error {
		if strings.HasPrefix(e, "W") {
			continue
		}

		errs = append(errs, e)
	}

	if len(errs) > 0 {
		return &APIError{Messages: errs}
	}

	return nil
}

// APIError is the error array of a failed response.
type APIError struct {
	Messages []string
}

func (e *APIError) Error() string {
	return "kraken api error: " + strings.Join(e.Messages, ", ")
}

// Has reports whether the error contains the given message, e.g. "EOrder:Unknown order".
func (e *APIError) Has(message string) bool {
	for _, m := range e.Messages {
		if m == message {
			return true
		}
	}

	return false
}
