package krakenfuturesapi

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// MillisecondTime is a unix timestamp in milliseconds, as the history and charts apis send it.
type MillisecondTime time.Time

func (t *MillisecondTime) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		*t = MillisecondTime(time.Time{})
		return nil
	}

	ms, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("krakenfuturesapi: invalid millisecond timestamp %s: %w", data, err)
	}

	*t = MillisecondTime(time.UnixMilli(ms).UTC())
	return nil
}

func (t MillisecondTime) Time() time.Time { return time.Time(t) }

// PriceLevel is a [price, size] pair of the order book.
type PriceLevel struct {
	Price fixedpoint.Value
	Size  fixedpoint.Value
}

func (p *PriceLevel) UnmarshalJSON(data []byte) error {
	var arr []fixedpoint.Value
	if err := json.Unmarshal(data, &arr); err != nil {
		return err
	}

	if len(arr) < 2 {
		return fmt.Errorf("krakenfuturesapi: invalid price level %s", data)
	}

	p.Price, p.Size = arr[0], arr[1]
	return nil
}

// Side is the side of an order.
type Side string

const (
	SideBuy  Side = "buy"
	SideSell Side = "sell"
)

// OrderType is the orderType of sendorder:
//
//	lmt          limit order
//	post         post-only limit order
//	ioc          immediate-or-cancel limit order
//	mkt          immediate-or-cancel order with 1% price protection
//	stp          stop order
//	take_profit  take profit order
//	trailing_stop
//	fok          fill-or-kill limit order
type OrderType string

const (
	OrderTypeLimit        OrderType = "lmt"
	OrderTypePostOnly     OrderType = "post"
	OrderTypeIOC          OrderType = "ioc"
	OrderTypeMarket       OrderType = "mkt"
	OrderTypeStop         OrderType = "stp"
	OrderTypeTakeProfit   OrderType = "take_profit"
	OrderTypeTrailingStop OrderType = "trailing_stop"
	OrderTypeFOK          OrderType = "fok"
)

// TriggerSignal is the price a stop or take profit order triggers on.
type TriggerSignal string

const (
	TriggerSignalMark  TriggerSignal = "mark"
	TriggerSignalIndex TriggerSignal = "index"
	TriggerSignalLast  TriggerSignal = "last"
)

// MarginMode is the margin mode of a leverage preference.
type MarginMode string

const (
	MarginModeIsolated MarginMode = "isolated"
	MarginModeCross    MarginMode = "cross"
)

// TickType selects the price series of the charts api.
type TickType string

const (
	TickTypeTrade TickType = "trade"
	TickTypeMark  TickType = "mark"
	TickTypeSpot  TickType = "spot"
)

// Resolution is a candle resolution of the charts api.
type Resolution string

const (
	Resolution1m  Resolution = "1m"
	Resolution5m  Resolution = "5m"
	Resolution15m Resolution = "15m"
	Resolution30m Resolution = "30m"
	Resolution1h  Resolution = "1h"
	Resolution4h  Resolution = "4h"
	Resolution12h Resolution = "12h"
	Resolution1d  Resolution = "1d"
	Resolution1w  Resolution = "1w"
)

// SortOrder is the order of the history events.
type SortOrder string

const (
	SortAsc  SortOrder = "asc"
	SortDesc SortOrder = "desc"
)
