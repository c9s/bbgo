package krakenapi

import (
	"github.com/c9s/requestgen"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

//go:generate -command PostRequest requestgen -method POST -responseType .APIResponse -responseDataField Result

// Trade is an own trade of /private/TradesHistory, keyed by the trade's txid, which the object
// itself does not carry: TxID is filled in from the key by the adapter.
type Trade struct {
	TxID string `json:"-"`

	// OrderTxID is the order id.
	OrderTxID string `json:"ordertxid"`

	PositionTxID string `json:"postxid"`

	// Pair is the asset pair, in the internal naming (XXBTZUSD).
	Pair string `json:"pair"`

	Time      UnixTime  `json:"time"`
	Side      Side      `json:"type"`
	OrderType OrderType `json:"ordertype"`

	// Price is the average price; Cost and Fee are in the quote currency, Volume in the base.
	Price  fixedpoint.Value `json:"price"`
	Cost   fixedpoint.Value `json:"cost"`
	Fee    fixedpoint.Value `json:"fee"`
	Volume fixedpoint.Value `json:"vol"`

	Margin   fixedpoint.Value `json:"margin"`
	Leverage string           `json:"leverage"`
	Misc     string           `json:"misc"`

	// TradeID is the numeric trade id.
	TradeID uint64 `json:"trade_id"`

	Maker bool `json:"maker"`

	AssetClass string `json:"aclass"`
}

// TradeMap is keyed by the trade's txid.
type TradeMap map[string]Trade

// Trades returns the trades with TxID filled in from the keys.
func (m TradeMap) Trades() []Trade {
	trades := make([]Trade, 0, len(m))
	for txID, t := range m {
		t.TxID = txID
		trades = append(trades, t)
	}

	return trades
}

type TradesHistoryResponse struct {
	Trades TradeMap `json:"trades"`
	Cursor *Cursor  `json:"cursor"`
}

// GetTradesHistoryRequest queries the own trades, newest first. It adds 2 to the REST call
// counter.
//
// start is exclusive and end inclusive. The offset pagination (ofs) is deprecated, so only the
// cursor pagination is modelled.
//
//go:generate PostRequest -url "/0/private/TradesHistory" -type GetTradesHistoryRequest -responseDataType .TradesHistoryResponse
type GetTradesHistoryRequest struct {
	client requestgen.AuthenticatedAPIClient

	// start and end are unix timestamps in seconds. They are int64 rather than time.Time with
	// the seconds tag, which requestgen would send as a JSON string; the API types them as
	// integers.
	start *int64 `param:"start"`
	end   *int64 `param:"end"`

	// pair filters the trades to a single pair.
	pair *string `param:"pair"`

	// limit is the page size, 1 to 100, 50 by default.
	limit *int `param:"limit"`

	withCursor *bool   `param:"with_cursor"`
	cursor     *string `param:"cursor"`
}

func (c *RestClient) NewGetTradesHistoryRequest() *GetTradesHistoryRequest {
	return &GetTradesHistoryRequest{client: c}
}
