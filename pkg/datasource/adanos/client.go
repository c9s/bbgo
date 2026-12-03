// Package adanos queries the Adanos Market Sentiment API.
package adanos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const cryptoMarketSentimentURL = "https://api.adanos.com/reddit/crypto/v1/market-sentiment"

// DataSource is a read-only client for Reddit crypto market sentiment.
type DataSource struct {
	apiKey string
	client *http.Client
}

// New creates a data source without making a network request.
func New(apiKey string) *DataSource {
	return &DataSource{
		apiKey: apiKey, // pragma: allowlist secret
		client: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				// Do not forward the API key to a redirect target.
				return http.ErrUseLastResponse
			},
		},
	}
}

// MarketSentiment is the aggregate reading across tracked Reddit crypto assets.
// Nil scores mean unavailable data, not a score of zero.
type MarketSentiment struct {
	BuzzScore      *float64          `json:"buzz_score"`
	Trend          *string           `json:"trend"`
	Mentions       int               `json:"mentions"`
	UniquePosts    int               `json:"unique_posts"`
	SubredditCount int               `json:"subreddit_count"`
	TotalUpvotes   int64             `json:"total_upvotes"`
	ActiveTickers  int               `json:"active_tickers"`
	SentimentScore *float64          `json:"sentiment_score"`
	BullishPct     int               `json:"bullish_pct"`
	BearishPct     int               `json:"bearish_pct"`
	TrendHistory   []float64         `json:"trend_history"`
	Drivers        []SentimentDriver `json:"drivers"`
}

// SentimentDriver is one of the tokens with the highest buzz in the period.
type SentimentDriver struct {
	Symbol         string   `json:"symbol"`
	Mentions       int      `json:"mentions"`
	BuzzScore      *float64 `json:"buzz_score"`
	SentimentScore *float64 `json:"sentiment_score"`
}

// QueryMarketSentiment accepts inclusive UTC dates in YYYY-MM-DD format.
// An empty from or to leaves that date to the API's default.
func (d *DataSource) QueryMarketSentiment(ctx context.Context, from, to string) (*MarketSentiment, error) {
	if d.apiKey == "" {
		return nil, errors.New("adanos: API key is required")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cryptoMarketSentimentURL, nil)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if from != "" {
		query.Set("from", from)
	}
	if to != "" {
		query.Set("to", to)
	}
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-API-Key", d.apiKey)

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("adanos: query market sentiment: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("adanos: query market sentiment: HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("adanos: read market sentiment: %w", err)
	}
	var result *MarketSentiment
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("adanos: decode market sentiment: %w", err)
	}
	if result == nil {
		return nil, errors.New("adanos: empty market sentiment response")
	}
	return result, nil
}
