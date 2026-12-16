package service

import (
	"context"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jmoiron/sqlx"

	"github.com/c9s/bbgo/pkg/types"
)

// ExecutionStore stores the trades and orders of one exchange session. It is
// what the session's execution feed writes to: see
// agent/design/0004-execution-feed-persistence.md.
//
// It stamps the session's margin, futures and isolated attributes on every
// record, the way Environment.BindSync does, and reads the records back with
// the same attributes, the way SyncTask does, so that the feed, the stream
// writers and `bbgo sync` agree on what is already stored.
type ExecutionStore struct {
	DB       *sqlx.DB
	Exchange types.ExchangeName

	IsMargin   bool
	IsFutures  bool
	IsIsolated bool
}

// NewExecutionStore creates a store for a session's exchange and attributes.
func NewExecutionStore(db *sqlx.DB, exchange types.ExchangeName, isMargin, isFutures, isIsolated bool) *ExecutionStore {
	return &ExecutionStore{
		DB:         db,
		Exchange:   exchange,
		IsMargin:   isMargin,
		IsFutures:  isFutures,
		IsIsolated: isIsolated,
	}
}

func (s *ExecutionStore) where(symbol string) sq.And {
	return sq.And{
		sq.Eq{"exchange": s.Exchange},
		sq.Eq{"symbol": symbol},
		sq.Eq{"is_margin": s.IsMargin},
		sq.Eq{"is_futures": s.IsFutures},
		sq.Eq{"is_isolated": s.IsIsolated},
	}
}

// LastTradeTime returns the time of the last stored trade of the symbol, or
// the zero time when none is stored.
func (s *ExecutionStore) LastTradeTime(ctx context.Context, symbol string) (time.Time, error) {
	return s.lastTime(ctx, "trades", "traded_at", symbol)
}

// LastOrderTime returns the creation time of the last stored order of the
// symbol, or the zero time when none is stored.
func (s *ExecutionStore) LastOrderTime(ctx context.Context, symbol string) (time.Time, error) {
	return s.lastTime(ctx, "orders", "created_at", symbol)
}

func (s *ExecutionStore) lastTime(ctx context.Context, table, column, symbol string) (time.Time, error) {
	query, args, err := sq.Select(column).
		From(table).
		Where(s.where(symbol)).
		OrderBy(column + " DESC").
		Limit(1).
		ToSql()
	if err != nil {
		return time.Time{}, err
	}

	var times []types.Time
	if err := s.DB.SelectContext(ctx, &times, query, args...); err != nil {
		return time.Time{}, fmt.Errorf("unable to query the last %s time of %s: %w", table, symbol, err)
	}

	if len(times) == 0 {
		return time.Time{}, nil
	}
	return times[0].Time(), nil
}

// TradeKeysSince returns the keys of the stored trades of the symbol traded at
// or after since.
func (s *ExecutionStore) TradeKeysSince(
	ctx context.Context, symbol string, since time.Time,
) (map[types.TradeKey]struct{}, error) {
	query, args, err := sq.Select("exchange", "symbol", "id", "side").
		From("trades").
		Where(append(s.where(symbol), sq.GtOrEq{"traded_at": since})).
		ToSql()
	if err != nil {
		return nil, err
	}

	var rows []struct {
		Exchange types.ExchangeName `db:"exchange"`
		Symbol   string             `db:"symbol"`
		ID       uint64             `db:"id"`
		Side     types.SideType     `db:"side"`
	}
	if err := s.DB.SelectContext(ctx, &rows, query, args...); err != nil {
		return nil, fmt.Errorf("unable to query the stored %s trades: %w", symbol, err)
	}

	keys := make(map[types.TradeKey]struct{}, len(rows))
	for _, r := range rows {
		keys[types.TradeKey{Exchange: r.Exchange, Symbol: r.Symbol, ID: r.ID, Side: r.Side}] = struct{}{}
	}
	return keys, nil
}

// OrderIDsSince returns the IDs of the stored orders of the symbol created at
// or after since.
func (s *ExecutionStore) OrderIDsSince(
	ctx context.Context, symbol string, since time.Time,
) (map[uint64]struct{}, error) {
	query, args, err := sq.Select("order_id").
		From("orders").
		Where(append(s.where(symbol), sq.GtOrEq{"created_at": since})).
		ToSql()
	if err != nil {
		return nil, err
	}

	var ids []uint64
	if err := s.DB.SelectContext(ctx, &ids, query, args...); err != nil {
		return nil, fmt.Errorf("unable to query the stored %s orders: %w", symbol, err)
	}

	set := make(map[uint64]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set, nil
}

// The trade upserts leave strategy and pnl alone, so that they never
// overwrite a value written by someone else. A stored trade gets its fee
// updated, which settles a trade first stored with its fee processing, but a
// copy of the trade without a fee never resets a stored fee to zero. The
// stored trade keeps the source it was first stored with.
//
// The order upserts store the order uuid the way OrderService does: binary
// on MySQL, which OrderService reads back with BIN_TO_UUID. A stored order is
// only updated by a copy that has executed at least as much, so that a late
// copy never takes a filled order back. MySQL compares the executed quantity
// at the scale of its DECIMAL(16, 8) column, so that a copy with the same
// quantity is not taken for one that has executed less.
//
// MySQL evaluates the assignments of ON DUPLICATE KEY UPDATE from left to
// right, and a column read after its assignment reads the new value: the
// columns a condition reads are assigned last.
const (
	mysqlUpsertTradeSQL = `INSERT INTO trades (id, order_id, order_uuid, exchange, price, quantity, quote_quantity, symbol, side, is_buyer, is_maker, traded_at, fee, fee_currency, is_margin, is_futures, is_isolated, source)
VALUES (:id, :order_id, IF(:order_uuid != '', UUID_TO_BIN(:order_uuid, true), ''), :exchange, :price, :quantity, :quote_quantity, :symbol, :side, :is_buyer, :is_maker, :traded_at, :fee, :fee_currency, :is_margin, :is_futures, :is_isolated, :source)
ON DUPLICATE KEY UPDATE
fee_currency=IF(:fee = 0 AND fee != 0, fee_currency, :fee_currency),
fee=IF(:fee = 0 AND fee != 0, fee, :fee),
source=IF(source = '', :source, source)`

	sqliteUpsertTradeSQL = `INSERT INTO trades (id, order_id, order_uuid, exchange, price, quantity, quote_quantity, symbol, side, is_buyer, is_maker, traded_at, fee, fee_currency, is_margin, is_futures, is_isolated, source)
VALUES (:id, :order_id, :order_uuid, :exchange, :price, :quantity, :quote_quantity, :symbol, :side, :is_buyer, :is_maker, :traded_at, :fee, :fee_currency, :is_margin, :is_futures, :is_isolated, :source)
ON CONFLICT (exchange, symbol, side, id) DO UPDATE SET
fee_currency=CASE WHEN excluded.fee = 0 AND trades.fee != 0 THEN trades.fee_currency ELSE excluded.fee_currency END,
fee=CASE WHEN excluded.fee = 0 AND trades.fee != 0 THEN trades.fee ELSE excluded.fee END,
source=CASE WHEN trades.source = '' THEN excluded.source ELSE trades.source END`

	mysqlUpsertOrderSQL = `INSERT INTO orders (exchange, order_id, client_order_id, order_type, status, symbol, price, stop_price, quantity, executed_quantity, side, is_working, time_in_force, created_at, updated_at, is_margin, is_futures, is_isolated, uuid, actual_order_id)
VALUES (:exchange, :order_id, :client_order_id, :order_type, :status, :symbol, :price, :stop_price, :quantity, :executed_quantity, :side, :is_working, :time_in_force, :created_at, :updated_at, :is_margin, :is_futures, :is_isolated, IF(:uuid != '', UUID_TO_BIN(:uuid, true), ''), :actual_order_id)
ON DUPLICATE KEY UPDATE
status=IF(ROUND(:executed_quantity, 8) >= executed_quantity, :status, status),
is_working=IF(ROUND(:executed_quantity, 8) >= executed_quantity, :is_working, is_working),
updated_at=IF(ROUND(:executed_quantity, 8) >= executed_quantity, :updated_at, updated_at),
executed_quantity=IF(ROUND(:executed_quantity, 8) >= executed_quantity, :executed_quantity, executed_quantity)`

	sqliteUpsertOrderSQL = `INSERT INTO orders (exchange, order_id, client_order_id, order_type, status, symbol, price, stop_price, quantity, executed_quantity, side, is_working, time_in_force, created_at, updated_at, is_margin, is_futures, is_isolated, uuid, actual_order_id)
VALUES (:exchange, :order_id, :client_order_id, :order_type, :status, :symbol, :price, :stop_price, :quantity, :executed_quantity, :side, :is_working, :time_in_force, :created_at, :updated_at, :is_margin, :is_futures, :is_isolated, :uuid, :actual_order_id)
ON CONFLICT (order_id, exchange) DO UPDATE SET status=excluded.status, executed_quantity=excluded.executed_quantity,
is_working=excluded.is_working, updated_at=excluded.updated_at
WHERE excluded.executed_quantity >= orders.executed_quantity`
)

func (s *ExecutionStore) isMySQL() bool {
	return s.DB.DriverName() == "mysql"
}

// UpsertTrades writes trades in one transaction, inserting the new ones and
// updating the fee of the stored ones.
func (s *ExecutionStore) UpsertTrades(ctx context.Context, trades []types.Trade) error {
	query := sqliteUpsertTradeSQL
	if s.isMySQL() {
		query = mysqlUpsertTradeSQL
	}

	return s.inTx(ctx, func(tx *sqlx.Tx) error {
		for _, trade := range trades {
			trade.IsMargin, trade.IsFutures, trade.IsIsolated = s.IsMargin, s.IsFutures, s.IsIsolated
			if _, err := tx.NamedExecContext(ctx, query, trade); err != nil {
				return fmt.Errorf("unable to write trade %s: %w", trade.Key(), err)
			}
		}
		return nil
	})
}

// UpsertOrders writes orders in one transaction, inserting the new ones and
// updating the state of the stored ones.
func (s *ExecutionStore) UpsertOrders(ctx context.Context, orders []types.Order) error {
	query := sqliteUpsertOrderSQL
	if s.isMySQL() {
		query = mysqlUpsertOrderSQL
	}

	return s.inTx(ctx, func(tx *sqlx.Tx) error {
		for _, order := range orders {
			order.IsMargin, order.IsFutures, order.IsIsolated = s.IsMargin, s.IsFutures, s.IsIsolated
			if _, err := tx.NamedExecContext(ctx, query, order); err != nil {
				return fmt.Errorf("unable to write order %s %d: %w", order.Symbol, order.OrderID, err)
			}
		}
		return nil
	})
}

func (s *ExecutionStore) inTx(ctx context.Context, f func(tx *sqlx.Tx) error) error {
	tx, err := s.DB.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}

	if err := f(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
