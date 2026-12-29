package maxapi

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/c9s/bbgo/pkg/types"
)

const (
	Buy  = 1
	Sell = -1
)

const (
	BookEventSnapshot string = "snapshot"
	BookEventUpdate   string = "update"
)

// messageHeader holds the fields that decide the type of a message.
//
// MAX uses keys that differ by case only, and encoding/json falls back to a
// case-insensitive match when no field has the exact name. So every struct in
// this package must declare both keys when a message has both: without Errors,
// the "E" list of an error message would be decoded into Event.
type messageHeader struct {
	Channel string          `json:"c"`
	Event   string          `json:"e"`
	Errors  json.RawMessage `json:"E"`
}

// ParseMessage parses a raw message from the MAX websocket, public or private,
// into one of the event types of this package, returned as a pointer.
func ParseMessage(payload []byte) (interface{}, error) {
	var header messageHeader
	if err := json.Unmarshal(payload, &header); err != nil {
		return nil, errors.Wrap(err, "failed to parse payload: "+string(payload))
	}

	switch header.Channel {
	case "kline":
		return unmarshalEvent[KLineEvent](payload)
	case "book":
		return unmarshalEvent[BookEvent](payload)
	case "trade":
		return parsePublicTradeEvent(payload)
	case "user":
		return parseUserEvent(header.Event, payload)
	}

	switch header.Event {
	case "authenticated":
		return unmarshalEvent[AuthEvent](payload)
	case "error":
		return unmarshalEvent[ErrorEvent](payload)
	case "subscribed", "unsubscribed":
		return unmarshalEvent[SubscriptionEvent](payload)
	}

	return nil, errors.Wrapf(ErrMessageTypeNotSupported, "payload %s", payload)
}

func unmarshalEvent[T any](payload []byte) (*T, error) {
	var e T
	if err := json.Unmarshal(payload, &e); err != nil {
		return nil, errors.Wrapf(err, "failed to unmarshal %T", e)
	}

	return &e, nil
}

type TradeEntry struct {
	Trend     string `json:"tr"`
	Price     string `json:"p"`
	Volume    string `json:"v"`
	Timestamp int64  `json:"T"`
}

func (e TradeEntry) Time() time.Time {
	return time.Unix(0, e.Timestamp*int64(time.Millisecond))
}

/*
	{
	  "c": "kline",
	  "M": "btcusdt",
	  "e": "update",
	  "T": 1602999650179,
	  "k": {
	    "ST": 1602999900000,
	    "ET": 1602999900000,
	    "M": "btcusdt",
	    "R": "5m",
	    "O": "11417.21",
	    "H": "11417.21",
	    "L": "11417.21",
	    "C": "11417.21",
	    "v": "0",
	    "ti": 0,
	    "x": false
	  }
	}
*/
type KLineEvent struct {
	Event     string `json:"e"`
	Market    string `json:"M"`
	Channel   string `json:"c"`
	KLine     KLine  `json:"k"`
	Timestamp int64  `json:"T"`
}

type PublicTradeEvent struct {
	Event     string       `json:"e"`
	Market    string       `json:"M"`
	Channel   string       `json:"c"`
	Trades    []TradeEntry `json:"t"`
	Timestamp int64        `json:"T"`
}

func (e *PublicTradeEvent) Time() time.Time {
	return time.Unix(0, e.Timestamp*int64(time.Millisecond))
}

func parsePublicTradeEvent(payload []byte) (*PublicTradeEvent, error) {
	event, err := unmarshalEvent[PublicTradeEvent](payload)
	if err != nil {
		return nil, err
	}

	for i := range event.Trades {
		event.Trades[i].Trend = strings.ToLower(event.Trades[i].Trend)
	}

	return event, nil
}

type BookEvent struct {
	Event         string                 `json:"e"`
	Market        string                 `json:"M"`
	Channel       string                 `json:"c"`
	Timestamp     int64                  `json:"T"` // Millisecond timestamp
	Bids          types.PriceVolumeSlice `json:"b"`
	Asks          types.PriceVolumeSlice `json:"a"`
	FirstUpdateID int64                  `json:"fi"`
	LastUpdateID  int64                  `json:"li"`
	Version       int64                  `json:"v"`
}

func (e *BookEvent) Time() time.Time {
	return time.Unix(0, e.Timestamp*int64(time.Millisecond))
}

func (e *BookEvent) OrderBook() (snapshot types.SliceOrderBook, err error) {
	snapshot.Symbol = strings.ToUpper(e.Market)
	snapshot.Time = e.Time()
	snapshot.Bids = e.Bids
	snapshot.Asks = e.Asks
	snapshot.LastUpdateId = e.LastUpdateID
	return snapshot, nil
}

type ErrorEvent struct {
	Event     string   `json:"e"`
	Timestamp int64    `json:"T"`
	Errors    []string `json:"E"`
	CommandID string   `json:"i"`
}

func (e ErrorEvent) Time() time.Time {
	return time.Unix(0, e.Timestamp*int64(time.Millisecond))
}

type SubscriptionEvent struct {
	Event         string         `json:"e"`
	Timestamp     int64          `json:"T"`
	CommandID     string         `json:"i"`
	Subscriptions []Subscription `json:"s"`
}

func (e SubscriptionEvent) Time() time.Time {
	return time.Unix(0, e.Timestamp*int64(time.Millisecond))
}
