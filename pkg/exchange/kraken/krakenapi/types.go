package krakenapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// UnixTime is a unix timestamp in seconds with an optional fraction, e.g. 1688666559.8974.
// Kraken sends it as a JSON number, and in a few places as a string.
//
// It is parsed from the literal, never through float64: a float64 holds only about 7 digits
// after the decimal point at this magnitude, and two fills of one order can be microseconds
// apart.
type UnixTime time.Time

func (t *UnixTime) UnmarshalJSON(data []byte) error {
	s := string(bytes.Trim(data, `"`))
	if s == "" || s == "null" || s == "0" {
		*t = UnixTime(time.Time{})
		return nil
	}

	parsed, err := parseUnixTime(s)
	if err != nil {
		return err
	}

	*t = UnixTime(parsed)
	return nil
}

func (t UnixTime) MarshalJSON() ([]byte, error) {
	tt := time.Time(t)
	if tt.IsZero() {
		return []byte("0"), nil
	}

	return []byte(strconv.FormatFloat(float64(tt.UnixNano())/1e9, 'f', -1, 64)), nil
}

func (t UnixTime) Time() time.Time {
	return time.Time(t)
}

func (t UnixTime) String() string {
	return time.Time(t).String()
}

func parseUnixTime(s string) (time.Time, error) {
	secPart, fracPart, _ := strings.Cut(s, ".")

	sec, err := strconv.ParseInt(secPart, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid unix time %q: %w", s, err)
	}

	var nsec int64
	if fracPart != "" {
		if len(fracPart) > 9 {
			fracPart = fracPart[:9]
		}

		fracPart += strings.Repeat("0", 9-len(fracPart))
		nsec, err = strconv.ParseInt(fracPart, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid unix time %q: %w", s, err)
		}
	}

	return time.Unix(sec, nsec).UTC(), nil
}

// PriceLevel is an order book entry, sent as an array `[<price>, <volume>, <timestamp>]`.
type PriceLevel struct {
	Price     fixedpoint.Value
	Volume    fixedpoint.Value
	Timestamp UnixTime
}

func (p *PriceLevel) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	if len(raw) < 3 {
		return fmt.Errorf("invalid price level %s: expected [price, volume, timestamp]", data)
	}

	if err := json.Unmarshal(raw[0], &p.Price); err != nil {
		return fmt.Errorf("invalid price level price %s: %w", raw[0], err)
	}

	if err := json.Unmarshal(raw[1], &p.Volume); err != nil {
		return fmt.Errorf("invalid price level volume %s: %w", raw[1], err)
	}

	return json.Unmarshal(raw[2], &p.Timestamp)
}

// OHLC is a candle, sent as an array
// `[<time>, <open>, <high>, <low>, <close>, <vwap>, <volume>, <count>]`, where time is the
// start time of the candle in unix seconds.
type OHLC struct {
	Time   UnixTime
	Open   fixedpoint.Value
	High   fixedpoint.Value
	Low    fixedpoint.Value
	Close  fixedpoint.Value
	VWAP   fixedpoint.Value
	Volume fixedpoint.Value
	Count  int64
}

func (o *OHLC) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}

	if len(raw) < 8 {
		return fmt.Errorf("invalid ohlc %s: expected 8 elements", data)
	}

	if err := json.Unmarshal(raw[0], &o.Time); err != nil {
		return fmt.Errorf("invalid ohlc time %s: %w", raw[0], err)
	}

	values := []*fixedpoint.Value{&o.Open, &o.High, &o.Low, &o.Close, &o.VWAP, &o.Volume}
	for i, v := range values {
		if err := json.Unmarshal(raw[i+1], v); err != nil {
			return fmt.Errorf("invalid ohlc element %d %s: %w", i+1, raw[i+1], err)
		}
	}

	return json.Unmarshal(raw[7], &o.Count)
}

// pairKeyedResult splits a result object that holds one entry per pair next to a "last"
// cursor, the shape of OHLC and Trades:
//
//	{"XXBTZUSD": [...], "last": 1797166800}
func pairKeyedResult(data []byte) (map[string]json.RawMessage, json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, nil, err
	}

	last := m["last"]
	delete(m, "last")
	return m, last, nil
}
