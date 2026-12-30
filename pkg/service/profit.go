package service

import (
	"context"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jmoiron/sqlx"
	"github.com/pkg/errors"

	"github.com/c9s/bbgo/pkg/types"
)

type ProfitService struct {
	DB *sqlx.DB
}

func (s *ProfitService) Load(ctx context.Context, id int64) (*types.Trade, error) {
	var trade types.Trade

	rows, err := s.DB.NamedQueryContext(ctx, "SELECT * FROM trades WHERE id = :id", map[string]interface{}{
		"id": id,
	})
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	if rows.Next() {
		err = rows.StructScan(&trade)
		return &trade, err
	}

	return nil, errors.Wrapf(ErrTradeNotFound, "trade id:%d not found", id)
}

func (s *ProfitService) Insert(profit types.Profit) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, err := s.DB.NamedExecContext(ctx, `
		INSERT INTO profits (
			strategy,
			strategy_instance_id,
			symbol,
			quote_currency,
			base_currency,
			average_cost,
			profit,
			net_profit,
			profit_margin,
			net_profit_margin,
			trade_id,
			price,
			quantity,
			quote_quantity,
			side,
			is_buyer,
			is_maker,
			fee,
			fee_currency,
			fee_in_usd,
			traded_at,
			exchange,
			is_margin,
			is_futures,
			is_isolated
		) VALUES (
			:strategy,
			:strategy_instance_id,
			:symbol,
			:quote_currency,
			:base_currency,
			:average_cost,
			:profit,
			:net_profit,
			:profit_margin,
			:net_profit_margin,
			:trade_id,
			:price,
			:quantity,
			:quote_quantity,
			:side,
			:is_buyer,
			:is_maker,
			:fee,
			:fee_currency,
			:fee_in_usd,
			:traded_at,
			:exchange,
			:is_margin,
			:is_futures,
			:is_isolated
	    )`,
		profit)
	return err
}

type ProfitQueryOptions struct {
	Strategy           string
	StrategyInstanceID string
	Symbol             string
	StartTime          time.Time // inclusive
	EndTime            time.Time // inclusive
}

// profitSelectColumns are the columns that types.Profit can scan. fee_in_usd is
// left out because it is nullable, and traded_at because it needs profitRow.
var profitSelectColumns = []string{
	"strategy", "strategy_instance_id",
	"symbol", "quote_currency", "base_currency", "average_cost",
	"profit", "net_profit", "profit_margin", "net_profit_margin",
	"trade_id", "price", "quantity", "quote_quantity", "side", "is_buyer", "is_maker",
	"fee", "fee_currency",
	"exchange", "is_margin", "is_futures", "is_isolated",
}

// profitRow reads traded_at with types.Time: sqlite3 returns it as a string,
// which time.Time can not scan.
type profitRow struct {
	types.Profit
	TradedTime types.Time `db:"traded_time"`
}

// QueryLast returns the latest profits that match the options, the newest first.
func (s *ProfitService) QueryLast(
	ctx context.Context, options ProfitQueryOptions, limit uint64,
) ([]types.Profit, error) {
	sel := sq.Select(profitSelectColumns...).Column("traded_at AS traded_time").From("profits")
	if options.Strategy != "" {
		sel = sel.Where(sq.Eq{"strategy": options.Strategy})
	}
	if options.StrategyInstanceID != "" {
		sel = sel.Where(sq.Eq{"strategy_instance_id": options.StrategyInstanceID})
	}
	if options.Symbol != "" {
		sel = sel.Where(sq.Eq{"symbol": options.Symbol})
	}
	if !options.StartTime.IsZero() {
		sel = sel.Where(sq.GtOrEq{"traded_at": options.StartTime})
	}
	if !options.EndTime.IsZero() {
		sel = sel.Where(sq.LtOrEq{"traded_at": options.EndTime})
	}

	sql, args, err := sel.OrderBy("traded_at DESC").Limit(limit).ToSql()
	if err != nil {
		return nil, err
	}

	var rows []profitRow
	if err := s.DB.SelectContext(ctx, &rows, sql, args...); err != nil {
		return nil, err
	}

	profits := make([]types.Profit, 0, len(rows))
	for _, row := range rows {
		row.Profit.TradedAt = row.TradedTime.Time()
		profits = append(profits, row.Profit)
	}
	return profits, nil
}

func (s *ProfitService) Delete(ctx context.Context, options ProfitQueryOptions) error {
	del := sq.Delete("profits")
	if options.Strategy != "" {
		del = del.Where(sq.Eq{"strategy": options.Strategy})
	}
	if options.StrategyInstanceID != "" {
		del = del.Where(sq.Eq{"strategy_instance_id": options.StrategyInstanceID})
	}
	if options.Symbol != "" {
		del = del.Where(sq.Eq{"symbol": options.Symbol})
	}
	if !options.StartTime.IsZero() {
		del = del.Where(sq.GtOrEq{"traded_at": options.StartTime})
	}
	if !options.EndTime.IsZero() {
		del = del.Where(sq.LtOrEq{"traded_at": options.EndTime})
	}
	sql, args, err := del.ToSql()
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, sql, args...)
	return err
}
