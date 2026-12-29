package maxapi

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pkg/errors"
	log "github.com/sirupsen/logrus"

	v3 "github.com/c9s/bbgo/pkg/exchange/max/maxapi/v3"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

type BaseEvent struct {
	Event     string `json:"e"`
	Timestamp int64  `json:"T"`
}

type OrderUpdate struct {
	Event     string       `json:"e"`
	ID        uint64       `json:"i"`
	Side      string       `json:"sd"`
	OrderType v3.OrderType `json:"ot"`

	Price     fixedpoint.Value `json:"p"`
	StopPrice fixedpoint.Value `json:"sp"`

	Volume       fixedpoint.Value `json:"v"`
	AveragePrice fixedpoint.Value `json:"ap"`
	State        v3.OrderState    `json:"S"`
	Market       string           `json:"M"`

	RemainingVolume fixedpoint.Value `json:"rv"`
	ExecutedVolume  fixedpoint.Value `json:"ev"`

	TradesCount int64 `json:"tc"`

	GroupID     uint32 `json:"gi"`
	ClientOID   string `json:"ci"`
	CreatedAtMs int64  `json:"T"`
	UpdateTime  int64  `json:"TU"`
}

type OrderUpdateEvent struct {
	BaseEvent

	Orders []OrderUpdate `json:"o"`
}

type OrderSnapshotEvent struct {
	BaseEvent

	Orders []OrderUpdate `json:"o"`
}

// unmarshalOrders decodes the orders one by one, so that a malformed order does
// not drop the other orders of the same message.
func unmarshalOrders(payload []byte) (BaseEvent, []OrderUpdate, error) {
	var e struct {
		BaseEvent
		Orders []json.RawMessage `json:"o"`
	}
	if err := json.Unmarshal(payload, &e); err != nil {
		return e.BaseEvent, nil, errors.Wrap(err, "failed to unmarshal order event")
	}

	var orders []OrderUpdate
	for _, raw := range e.Orders {
		var o OrderUpdate
		if err := json.Unmarshal(raw, &o); err != nil {
			log.WithError(err).Errorf("failed to unmarshal order: %s", raw)
			continue
		}

		orders = append(orders, o)
	}

	return e.BaseEvent, orders, nil
}

type TradeUpdate struct {
	ID     uint64           `json:"i"`
	Side   string           `json:"sd"`
	Price  fixedpoint.Value `json:"p"`
	Volume fixedpoint.Value `json:"v"`
	Funds  fixedpoint.Value `json:"fn"`
	Market string           `json:"M"`

	Fee           fixedpoint.Value `json:"f"`
	FeeCurrency   string           `json:"fc"`
	FeeDiscounted bool             `json:"fd"`

	Timestamp  types.MillisecondTimestamp `json:"T"`
	UpdateTime types.MillisecondTimestamp `json:"TU"`

	OrderID uint64 `json:"oi"`

	Maker bool `json:"m"`
}

type TradeUpdateEvent struct {
	BaseEvent
	Trades []TradeUpdate `json:"t"`
}

type TradeSnapshotEvent struct {
	BaseEvent
	Trades []TradeUpdate `json:"t"`
}

type BalanceMessage struct {
	Currency  string           `json:"cu"`
	Available fixedpoint.Value `json:"av"`
	Locked    fixedpoint.Value `json:"l"`

	SubAccount string `json:"sa,omitempty"`
}

func (m *BalanceMessage) Balance() (*types.Balance, error) {
	return &types.Balance{
		Currency:  strings.ToUpper(m.Currency),
		Locked:    m.Locked,
		Available: m.Available,
	}, nil
}

type AccountUpdateEvent struct {
	BaseEvent
	Balances []BalanceMessage `json:"B"`
}

type AccountSnapshotEvent struct {
	BaseEvent
	Balances []BalanceMessage `json:"B"`
}

type ADRatio struct {
	ADRatio     fixedpoint.Value `json:"ad"`
	AssetInUSDT fixedpoint.Value `json:"as"`
	DebtInUSDT  fixedpoint.Value `json:"db"`
	IndexPrices []struct {
		Market string           `json:"M"`
		Price  fixedpoint.Value `json:"p"`
	} `json:"idxp"`
	TU types.MillisecondTimestamp `json:"TU"`
}

func (r *ADRatio) String() string {
	return fmt.Sprintf("ADRatio: %v Asset: %v USDT, Debt: %v USDT (Mark Prices: %+v)", r.ADRatio, r.AssetInUSDT, r.DebtInUSDT, r.IndexPrices)
}

type ADRatioEvent struct {
	ADRatio ADRatio `json:"ad"`
}

type Debt struct {
	Currency      string                     `json:"cu"`
	DebtPrincipal fixedpoint.Value           `json:"dbp"`
	DebtInterest  fixedpoint.Value           `json:"dbi"`
	TU            types.MillisecondTimestamp `json:"TU"`
}

func (d *Debt) String() string {
	return fmt.Sprintf("Debt %s %v (Interest %v)", d.Currency, d.DebtPrincipal, d.DebtInterest)
}

type DebtEvent struct {
	Debts []Debt `json:"db"`
}

// parseUserEvent parses a message of the "user" channel.
func parseUserEvent(eventType string, payload []byte) (interface{}, error) {
	switch eventType {
	case "order_snapshot", "mwallet_order_snapshot":
		base, orders, err := unmarshalOrders(payload)
		if err != nil {
			return nil, err
		}
		return &OrderSnapshotEvent{BaseEvent: base, Orders: orders}, nil

	case "order_update", "mwallet_order_update":
		base, orders, err := unmarshalOrders(payload)
		if err != nil {
			return nil, err
		}
		return &OrderUpdateEvent{BaseEvent: base, Orders: orders}, nil

	case "trade_snapshot", "mwallet_trade_snapshot":
		return unmarshalEvent[TradeSnapshotEvent](payload)

	// trade_fast_update and mwallet_trade_fast_update are deprecated
	case "trade_update", "fast_trade_update", "trade_fast_update",
		"mwallet_trade_update", "mwallet_trade_fast_update", "mwallet_fast_trade_update":
		return unmarshalEvent[TradeUpdateEvent](payload)

	case "ad_ratio_snapshot", "ad_ratio_update":
		return unmarshalEvent[ADRatioEvent](payload)

	case "borrowing_snapshot", "borrowing_update":
		return unmarshalEvent[DebtEvent](payload)

	case "account_snapshot", "account_update", "mwallet_account_snapshot", "mwallet_account_update":
		return unmarshalEvent[AccountUpdateEvent](payload)

	case "error":
		logger.Errorf("error %s", payload)
	}

	return nil, errors.Wrapf(ErrMessageTypeNotSupported, "private message %s", payload)
}
