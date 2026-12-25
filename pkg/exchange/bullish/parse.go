package bullish

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/c9s/bbgo/pkg/exchange/bullish/bullishapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// The data types of the WebSocket payloads, the dataType field of a message.
const (
	dataTypeLevel2       = "V1TALevel2"
	dataTypeLevel1       = "V1TALevel1"
	dataTypeTrades       = "V1TAAnonymousTradeUpdate"
	dataTypeOrder        = "V1TAOrder"
	dataTypeTrade        = "V1TATrade"
	dataTypeAssetAccount = "V1TAAssetAccount"
	dataTypeError        = "V1TAErrorResponse"
)

const messageTypeSnapshot = "snapshot"

// rpcRequest is a JSON-RPC command: subscribe, unsubscribe or keepalivePing.
type rpcRequest struct {
	JSONRPC string            `json:"jsonrpc"`
	Type    string            `json:"type"`
	Method  string            `json:"method"`
	Params  map[string]string `json:"params"`
	ID      string            `json:"id"`
}

// rpcResponse is the reply to a command. responseCode is a string, except in the keepalive
// pong where it is a number, so it is decoded as raw JSON.
type rpcResponse struct {
	ID     string `json:"id"`
	Result *struct {
		ResponseCode     json.RawMessage `json:"responseCode"`
		ResponseCodeName string          `json:"responseCodeName"`
		Message          string          `json:"message"`
	} `json:"result"`
	Error *rpcError `json:"error"`
}

type rpcError struct {
	Code          json.RawMessage `json:"code"`
	ErrorCode     json.RawMessage `json:"errorCode"`
	ErrorCodeName string          `json:"errorCodeName"`
	Message       string          `json:"message"`
}

func (e *rpcError) String() string {
	return fmt.Sprintf("%s %s %s", bytes.Trim(e.ErrorCode, `"`), e.ErrorCodeName, e.Message)
}

// dataMessage is a data message: a snapshot (data is an array for the private topics) or an
// update.
type dataMessage struct {
	Type     string          `json:"type"`
	DataType string          `json:"dataType"`
	Data     json.RawMessage `json:"data"`
}

// L2BookEvent is a full snapshot of the top of the order book. Every l2Orderbook message is
// one; there are no incremental updates.
type L2BookEvent struct {
	Symbol              string                     `json:"symbol"`
	Bids                []fixedpoint.Value         `json:"bids"`
	Asks                []fixedpoint.Value         `json:"asks"`
	SequenceNumberRange []int64                    `json:"sequenceNumberRange"`
	Timestamp           types.MillisecondTimestamp `json:"timestamp"`
}

// L1BookEvent is the best bid and ask: [price, quantity] each.
type L1BookEvent struct {
	Symbol         string                     `json:"symbol"`
	Bid            []fixedpoint.Value         `json:"bid"`
	Ask            []fixedpoint.Value         `json:"ask"`
	SequenceNumber string                     `json:"sequenceNumber"`
	Timestamp      types.MillisecondTimestamp `json:"timestamp"`
}

// MarketTradesEvent is a batch of public trades. The snapshot sent on subscription carries the
// latest 100 trades.
type MarketTradesEvent struct {
	Snapshot bool                     `json:"-"`
	Symbol   string                   `json:"symbol"`
	Trades   []bullishapi.MarketTrade `json:"trades"`
}

// OrdersEvent carries order updates of the private orders topic.
type OrdersEvent struct {
	Snapshot bool
	Orders   []bullishapi.Order
}

// TradesEvent carries the trades of the trading account, from the private trades topic.
type TradesEvent struct {
	Snapshot bool
	Trades   []bullishapi.Trade
}

// AssetAccountsEvent carries balances of the private assetAccounts topic. The snapshot holds
// every asset.
type AssetAccountsEvent struct {
	Snapshot bool
	Accounts []bullishapi.AssetAccount
}

// ErrorEvent is an error sent as a data message.
type ErrorEvent struct {
	ErrorCode     json.RawMessage `json:"errorCode"`
	ErrorCodeName string          `json:"errorCodeName"`
	Message       string          `json:"message"`
}

// parseWebSocketEvent parses a message of any of the Bullish WebSockets.
func parseWebSocketEvent(in []byte) (interface{}, error) {
	var probe struct {
		ID       *string `json:"id"`
		DataType string  `json:"dataType"`
	}

	if err := json.Unmarshal(in, &probe); err != nil {
		return nil, err
	}

	if probe.DataType == "" {
		if probe.ID == nil {
			return nil, nil
		}

		var resp rpcResponse
		if err := json.Unmarshal(in, &resp); err != nil {
			return nil, err
		}

		if resp.Result != nil && resp.Result.Message == "Keep alive pong" {
			return &types.WebsocketPongEvent{}, nil
		}

		return &resp, nil
	}

	var msg dataMessage
	if err := json.Unmarshal(in, &msg); err != nil {
		return nil, err
	}

	snapshot := msg.Type == messageTypeSnapshot

	switch msg.DataType {
	case dataTypeLevel2:
		var e L2BookEvent
		if err := json.Unmarshal(msg.Data, &e); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		return &e, nil

	case dataTypeLevel1:
		var e L1BookEvent
		if err := json.Unmarshal(msg.Data, &e); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		return &e, nil

	case dataTypeTrades:
		var e MarketTradesEvent
		if err := json.Unmarshal(msg.Data, &e); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		e.Snapshot = snapshot
		return &e, nil

	case dataTypeOrder:
		var orders []bullishapi.Order
		if err := unmarshalOneOrMany(msg.Data, &orders); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		return &OrdersEvent{Snapshot: snapshot, Orders: orders}, nil

	case dataTypeTrade:
		var trades []bullishapi.Trade
		if err := unmarshalOneOrMany(msg.Data, &trades); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		return &TradesEvent{Snapshot: snapshot, Trades: trades}, nil

	case dataTypeAssetAccount:
		var accounts []bullishapi.AssetAccount
		if err := unmarshalOneOrMany(msg.Data, &accounts); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		return &AssetAccountsEvent{Snapshot: snapshot, Accounts: accounts}, nil

	case dataTypeError:
		var e ErrorEvent
		if err := json.Unmarshal(msg.Data, &e); err != nil {
			return nil, fmt.Errorf("unmarshal %s: %w", msg.DataType, err)
		}

		return &e, nil
	}

	return nil, nil
}

// unmarshalOneOrMany decodes the data of a private topic: an array in a snapshot, one object
// in an update.
func unmarshalOneOrMany[T any](data json.RawMessage, out *[]T) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '[' {
		return json.Unmarshal(data, out)
	}

	var one T
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}

	*out = []T{one}
	return nil
}

// toGlobalPriceVolumes converts the flat [price, quantity, price, quantity, ...] levels of an
// l2Orderbook message.
func toGlobalPriceVolumes(flat []fixedpoint.Value) types.PriceVolumeSlice {
	out := make(types.PriceVolumeSlice, 0, len(flat)/2)
	for i := 0; i+1 < len(flat); i += 2 {
		out = append(out, types.PriceVolume{Price: flat[i], Volume: flat[i+1]})
	}

	return out
}

func (e *L2BookEvent) toGlobalOrderBook() types.SliceOrderBook {
	return types.SliceOrderBook{
		Symbol: e.Symbol,
		Time:   e.Timestamp.Time(),
		Bids:   toGlobalPriceVolumes(e.Bids),
		Asks:   toGlobalPriceVolumes(e.Asks),
	}
}

func (e *L1BookEvent) toGlobalBookTicker() types.BookTicker {
	t := types.BookTicker{Symbol: e.Symbol}
	if len(e.Bid) == 2 {
		t.Buy, t.BuySize = e.Bid[0], e.Bid[1]
	}

	if len(e.Ask) == 2 {
		t.Sell, t.SellSize = e.Ask[0], e.Ask[1]
	}

	return t
}

func toGlobalMarketTrade(t bullishapi.MarketTrade) types.Trade {
	side := toGlobalSide(t.Side)
	return types.Trade{
		ID:            parseID(t.TradeID),
		Exchange:      types.ExchangeBullish,
		Price:         t.Price,
		Quantity:      t.Quantity,
		QuoteQuantity: t.Price.Mul(t.Quantity),
		Symbol:        t.Symbol,
		Side:          side,
		IsBuyer:       side == types.SideTypeBuy,
		IsMaker:       !t.IsTaker,
		Time:          types.Time(t.CreatedAtTimestamp.Time()),
	}
}
