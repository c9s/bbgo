package types

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/slack-go/slack"

	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/util/templateutil"
)

func init() {
	// make sure we can cast Trade to PlainText
	_ = PlainText(Trade{})
	_ = PlainText(&Trade{})
}

type TradeSlice struct {
	mu     sync.Mutex
	Trades []Trade
}

func NewTradeSlice(cap int) *TradeSlice {
	return &TradeSlice{
		Trades: make([]Trade, 0, cap),
	}
}

func (s *TradeSlice) Copy() []Trade {
	s.mu.Lock()
	slice := make([]Trade, len(s.Trades))
	copy(slice, s.Trades)
	s.mu.Unlock()

	return slice
}

func (s *TradeSlice) Reverse() {
	slice := s.Trades
	for i, j := 0, len(slice)-1; i < j; i, j = i+1, j-1 {
		slice[i], slice[j] = slice[j], slice[i]
	}
}

func (s *TradeSlice) Append(t Trade) {
	s.mu.Lock()
	s.Trades = append(s.Trades, t)
	s.mu.Unlock()
}

func (s *TradeSlice) Truncate(size int) {
	s.mu.Lock()

	if len(s.Trades) > size {
		s.Trades = s.Trades[len(s.Trades)-1-size:]
	}

	s.mu.Unlock()
}

type Trade struct {
	// GID is the global ID
	GID int64 `json:"gid" db:"gid"`

	// ID is the source trade ID
	ID            uint64           `json:"id" db:"id"`
	OrderID       uint64           `json:"orderID" db:"order_id"`
	OrderUUID     string           `json:"orderUUID,omitempty" db:"order_uuid"`
	Exchange      ExchangeName     `json:"exchange" db:"exchange"`
	Price         fixedpoint.Value `json:"price" db:"price"`
	Quantity      fixedpoint.Value `json:"quantity" db:"quantity"`
	QuoteQuantity fixedpoint.Value `json:"quoteQuantity" db:"quote_quantity"`
	Symbol        string           `json:"symbol" db:"symbol"`

	Side          SideType         `json:"side" db:"side"`
	IsBuyer       bool             `json:"isBuyer" db:"is_buyer"`
	IsMaker       bool             `json:"isMaker" db:"is_maker"`
	Time          Time             `json:"tradedAt" db:"traded_at"`
	Fee           fixedpoint.Value `json:"fee" db:"fee"`
	FeeCurrency   string           `json:"feeCurrency" db:"fee_currency"`
	FeeProcessing bool             `json:"feeProcessing" db:"-"`

	// FeeDiscounted is an optional field which indicates whether the trade is using the platform fee token for discount.
	// When FeeDiscounted = true, means the fee is deducted outside the trade
	// By default, it's set to false.
	// This is only used by the MAX exchange
	FeeDiscounted bool `json:"feeDiscounted" db:"-"`

	IsMargin   bool `json:"isMargin" db:"is_margin"`
	IsFutures  bool `json:"isFutures" db:"is_futures"`
	IsIsolated bool `json:"isIsolated" db:"is_isolated"`

	// The following fields are null-able fields

	// StrategyID is the strategy that execute this trade
	StrategyID sql.NullString `json:"strategyID" db:"strategy"`

	// PnL is the profit and loss value of the executed trade
	PnL sql.NullFloat64 `json:"pnl" db:"pnl"`

	InsertedAt *Time `json:"insertedAt" db:"inserted_at"`

	Tag string `json:"tags" db:"-"`

	// Source records where the trade came from. It is set by the execution
	// feed and is empty for a trade read straight from a stream or an API.
	// The stored value is where the trade was first seen.
	Source TradeSource `json:"source,omitempty" db:"source"`
}

// TradeSource is where a trade was received from.
type TradeSource string

const (
	// TradeSourceStream is a trade received from the user data stream.
	TradeSourceStream TradeSource = "stream"

	// TradeSourceRest is a trade the stream missed, recovered by a REST query.
	TradeSourceRest TradeSource = "rest"

	// TradeSourceReconcile is a trade recovered while reconciling an order
	// whose executed quantity exceeded the trades seen for it.
	TradeSourceReconcile TradeSource = "reconcile"
)

func (trade Trade) HasTag(tag string) bool {
	return trade.Tag == tag
}

func (trade Trade) CsvHeader() []string {
	return []string{"id", "order_id", "exchange", "symbol", "price", "quantity", "quote_quantity", "side", "is_buyer", "is_maker", "fee", "fee_currency", "time"}
}

func (trade Trade) CsvRecords() [][]string {
	return [][]string{
		{
			strconv.FormatUint(trade.ID, 10),
			strconv.FormatUint(trade.OrderID, 10),
			trade.Exchange.String(),
			trade.Symbol,
			trade.Price.String(),
			trade.Quantity.String(),
			trade.QuoteQuantity.String(),
			trade.Side.String(),
			strconv.FormatBool(trade.IsBuyer),
			strconv.FormatBool(trade.IsMaker),
			trade.Fee.String(),
			trade.FeeCurrency,
			trade.Time.Time().Format(time.RFC1123),
		},
	}
}

// PositionDelta returns the position delta of this trade
// BUY trade -> positive quantity
// SELL trade -> negative quantity
func (trade Trade) PositionDelta() fixedpoint.Value {
	q := trade.Quantity
	switch trade.Side {
	case SideTypeSell:
		return q.Neg()

	case SideTypeBuy:
		return q

	case SideTypeSelf:
		return fixedpoint.Zero
	}
	return fixedpoint.Zero
}

/*func trimTrailingZero(a string) string {
	index := strings.Index(a, ".")
	if index == -1 {
		return a
	}

	var c byte
	var i int
	for i = len(a) - 1; i >= 0; i-- {
		c = a[i]
		if c == '0' {
			continue
		} else if c == '.' {
			return a[0:i]
		} else {
			return a[0 : i+1]
		}
	}
	return a
}

func trimTrailingZero(a float64) string {
	return trimTrailingZero(fmt.Sprintf("%f", a))
}*/

// String is for console output
func (trade Trade) String() string {
	orderID := trade.OrderUUID
	if orderID == "" {
		orderID = strconv.FormatUint(trade.OrderID, 10)
	}
	return fmt.Sprintf("TRADE %s %s %4s %-4s @ %-6s | AMOUNT %s | FEE %s %s | OrderID %s | TID %d | %s | %s",
		trade.Exchange.String(),
		trade.Symbol,
		trade.Side,
		trade.Quantity.String(),
		trade.Price.String(),
		trade.QuoteQuantity.String(),
		trade.Fee.String(),
		trade.FeeCurrency,
		orderID,
		trade.ID,
		trade.Time.Time().Format(time.StampMilli),
		trade.Liquidity(),
	)
}

// PlainText is used for telegram-styled messages
func (trade Trade) PlainText() string {
	return fmt.Sprintf("Trade %s %s %s %s @ %s, amount %s, fee %s %s",
		trade.Exchange.String(),
		trade.Symbol,
		trade.Side,
		trade.Quantity.String(),
		trade.Price.String(),
		trade.QuoteQuantity.String(),
		trade.Fee.String(),
		trade.FeeCurrency)
}

var slackTradeTextTemplate = ":handshake: Trade {{ .Symbol }} {{ .Side }} {{ .Quantity }} @ {{ .Price  }}"

func (trade Trade) SlackAttachment() slack.Attachment {
	var color = "#DC143C"

	if trade.IsBuyer {
		color = "#228B22"
	}

	liquidity := trade.Liquidity()
	text := templateutil.Render(slackTradeTextTemplate, trade)

	fields := []slack.AttachmentField{
		{Title: "QuoteQuantity", Value: trade.QuoteQuantity.String(), Short: true},
		{Title: "Fee", Value: trade.Fee.String() + " " + trade.FeeCurrency, Short: true},
		{Title: "Liquidity", Value: liquidity, Short: true},
	}

	if trade.OrderUUID != "" {
		fields = append(
			fields,
			slack.AttachmentField{
				Title: "Order ID",
				Value: fmt.Sprintf("%s (%s)", trade.OrderUUID, strconv.FormatUint(trade.OrderID, 10)),
				Short: false,
			})
	} else {
		fields = append(
			fields,
			slack.AttachmentField{
				Title: "Order ID",
				Value: strconv.FormatUint(trade.OrderID, 10),
				Short: true,
			})
	}

	return slack.Attachment{
		Text: text,
		// Title: ...
		// Pretext: pretext,
		Color:      color,
		Fields:     fields,
		FooterIcon: ExchangeFooterIcon(trade.Exchange),
		Footer:     strings.ToLower(trade.Exchange.String()) + templateutil.Render(" traded at {{ . }}", trade.Time.Time().Format(time.StampMilli)),
	}
}

func (trade Trade) Liquidity() (o string) {
	if trade.IsMaker {
		o = "MAKER"
	} else {
		o = "TAKER"
	}

	return o
}

// Key returns the identity of the trade.
func (trade Trade) Key() TradeKey {
	return TradeKey{
		Exchange: trade.Exchange,
		Symbol:   trade.Symbol,
		ID:       trade.ID,
		Side:     trade.Side,
	}
}

// TradeKey identifies a trade. It matches the unique key of the trades table.
//
// Symbol is part of the key because some exchanges (Binance) number trades per
// symbol, so the same ID can appear on two symbols of one session. Side is part
// of the key because a self-trade carries one ID for both sides.
type TradeKey struct {
	Exchange ExchangeName
	Symbol   string
	ID       uint64
	Side     SideType
}

func (k TradeKey) String() string {
	return k.Exchange.String() + "-" + k.Symbol + "-" + strconv.FormatUint(k.ID, 10) + "-" + k.Side.String()
}

// Validate checks the mandatory fields of Trade and returns an error if any are invalid.
// Mandatory fields: Symbol, Price, Quantity, Side, Time.
func (trade Trade) Validate() error {
	if trade.Symbol == "" {
		return fmt.Errorf("trade symbol is empty")
	}
	if trade.Price.Sign() <= 0 {
		return fmt.Errorf("trade price must be positive, got %s", trade.Price.String())
	}
	if trade.Quantity.Sign() <= 0 {
		return fmt.Errorf("trade quantity must be positive, got %s", trade.Quantity.String())
	}
	if trade.Side != SideTypeBuy && trade.Side != SideTypeSell {
		return fmt.Errorf("trade side must be buy or sell, got %s", trade.Side.String())
	}
	if trade.Time.Time().IsZero() {
		return fmt.Errorf("trade time is zero")
	}

	return nil
}

// LogFields returns logrus.Fields for structured logging
func (trade Trade) LogFields() logrus.Fields {
	orderID := trade.OrderUUID
	if orderID == "" {
		orderID = strconv.FormatUint(trade.OrderID, 10)
	}

	return logrus.Fields{
		"exchange":  trade.Exchange.String(),
		"symbol":    trade.Symbol,
		"side":      trade.Side,
		"order_id":  orderID,
		"trade_id":  trade.ID,
		"time":      trade.Time.Time().Format(time.RFC3339Nano),
		"liquidity": trade.Liquidity(),
	}
}
