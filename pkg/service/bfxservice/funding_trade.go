// Package bfxservice holds the services for the data only Bitfinex has.
package bfxservice

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/sirupsen/logrus"

	"github.com/c9s/bbgo/pkg/exchange/bitfinex/bfxapi"
	"github.com/c9s/bbgo/pkg/fixedpoint"
	"github.com/c9s/bbgo/pkg/types"
)

// insertBatchSize keeps the number of bound variables per statement (6 per row)
// under the sqlite3 default limit of 999.
const insertBatchSize = 150

// FundingTrade is a public funding trade of Bitfinex, i.e. the market data and not the trades of an account.
type FundingTrade struct {
	ID   int64
	Time types.Time

	// Amount is signed as Bitfinex returns it: positive for bought, negative for sold
	Amount fixedpoint.Value

	// Rate is the daily rate
	Rate fixedpoint.Value

	// Period is the loan period in days
	Period int
}

// fundingTradeRow reads the decimals as float64, which is what sqlite3 returns. They are not scanned into
// fixedpoint.Value directly, because it truncates: 0.00000003 would be read as 0.00000002.
type fundingTradeRow struct {
	ID     int64      `db:"trade_id"`
	Time   types.Time `db:"time"`
	Amount float64    `db:"amount"`
	Rate   float64    `db:"rate"`
	Period int        `db:"period"`
}

func (r fundingTradeRow) toFundingTrade() (t FundingTrade, err error) {
	t = FundingTrade{ID: r.ID, Time: types.Time(r.Time.Time().UTC()), Period: r.Period}
	if t.Amount, err = roundToFixedpoint(r.Amount); err != nil {
		return t, err
	}

	t.Rate, err = roundToFixedpoint(r.Rate)
	return t, err
}

// roundToFixedpoint rounds f to the 8 decimals Bitfinex uses for the funding rates and amounts
func roundToFixedpoint(f float64) (fixedpoint.Value, error) {
	return fixedpoint.NewFromString(strconv.FormatFloat(f, 'f', 8, 64))
}

// FundingTradeService syncs and queries the public funding trades of Bitfinex.
//
// The stored trades of a symbol always cover one contiguous time range: Sync only
// extends the range at its two ends, so an interrupted sync leaves no gap behind.
type FundingTradeService struct {
	DB *sqlx.DB
}

// Sync stores the public funding trades of symbol from since until now and returns the number of the new ones.
// It resumes from the stored trades, and backfills the older ones when since is before the first stored trade.
func (s *FundingTradeService) Sync(
	ctx context.Context, client *bfxapi.Client, symbol string, since time.Time,
) (int, error) {
	if err := ValidateFundingSymbol(symbol); err != nil {
		return 0, err
	}

	logger := logrus.WithFields(logrus.Fields{"service": "bfxservice", "symbol": symbol})
	return s.sync(ctx, NewFundingTradeSyncer(client, symbol, logger), since)
}

func (s *FundingTradeService) sync(ctx context.Context, syncer *FundingTradeSyncer, since time.Time) (int, error) {
	total := 0
	store := func(trades []FundingTrade) error {
		n, err := s.Insert(ctx, syncer.symbol, trades)
		total += n
		if err != nil {
			return fmt.Errorf("unable to store funding trades of %s: %w", syncer.symbol, err)
		}

		return nil
	}

	first, last, ok, err := s.StoredRange(ctx, syncer.symbol)
	if err != nil {
		return 0, err
	}

	if !ok {
		return total, syncer.Forward(ctx, since, store)
	}

	// always resume from the last stored trade, even if it's before since, to keep the range contiguous
	if err := syncer.Forward(ctx, last, store); err != nil {
		return total, err
	}

	if since.Before(first) {
		// newest first, so that the range stays contiguous when the backfill is interrupted
		if err := syncer.Backward(ctx, since, first, store); err != nil {
			return total, err
		}
	}

	return total, nil
}

// StoredRange returns the times of the first and the last stored trades of symbol, ok is false when there is none.
func (s *FundingTradeService) StoredRange(ctx context.Context, symbol string) (first, last time.Time, ok bool, err error) {
	for _, q := range []struct {
		order string
		dst   *time.Time
	}{{"ASC", &first}, {"DESC", &last}} {
		var t types.Time
		row := s.DB.QueryRowContext(ctx,
			"SELECT `time` FROM bitfinex_public_funding_trades WHERE symbol = ? ORDER BY `time` "+q.order+" LIMIT 1",
			symbol)
		if err := row.Scan(&t); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return time.Time{}, time.Time{}, false, nil
			}

			return time.Time{}, time.Time{}, false, err
		}

		*q.dst = t.Time().UTC()
	}

	return first, last, true, nil
}

// Insert stores the trades in one transaction, ignores the ones that are already stored
// and returns the number of the new ones.
func (s *FundingTradeService) Insert(ctx context.Context, symbol string, trades []FundingTrade) (int, error) {
	if len(trades) == 0 {
		return 0, nil
	}

	verb := "INSERT OR IGNORE"
	if s.DB.DriverName() == "mysql" {
		verb = "INSERT IGNORE"
	}

	tx, err := s.DB.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}

	defer func() { _ = tx.Rollback() }()

	var inserted int64
	for start := 0; start < len(trades); start += insertBatchSize {
		batch := trades[start:min(start+insertBatchSize, len(trades))]

		placeholders := make([]string, 0, len(batch))
		args := make([]any, 0, len(batch)*6)
		for _, t := range batch {
			placeholders = append(placeholders, "(?, ?, ?, ?, ?, ?)")
			args = append(args, symbol, t.ID, t.Amount, t.Rate, t.Period, t.Time.Time().UTC())
		}

		query := verb + " INTO bitfinex_public_funding_trades (symbol, trade_id, amount, rate, period, `time`) VALUES " +
			strings.Join(placeholders, ", ")
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}

		n, err := result.RowsAffected()
		if err != nil {
			return 0, err
		}

		inserted += n
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}

	return int(inserted), nil
}

// Query returns the trades of symbol in [since, until), ordered by time. A zero until means no upper bound.
func (s *FundingTradeService) Query(ctx context.Context, symbol string, since, until time.Time) ([]FundingTrade, error) {
	query := "SELECT trade_id, amount, rate, period, `time` FROM bitfinex_public_funding_trades " +
		"WHERE symbol = ? AND `time` >= ?"
	args := []any{symbol, since.UTC()}
	if !until.IsZero() {
		query += " AND `time` < ?"
		args = append(args, until.UTC())
	}

	rows, err := s.DB.QueryxContext(ctx, query+" ORDER BY `time` ASC, trade_id ASC", args...)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	var trades []FundingTrade
	for rows.Next() {
		var r fundingTradeRow
		if err := rows.StructScan(&r); err != nil {
			return nil, err
		}

		t, err := r.toFundingTrade()
		if err != nil {
			return nil, err
		}

		trades = append(trades, t)
	}

	return trades, rows.Err()
}

// ValidateFundingSymbol returns an error if symbol is not a funding symbol like fUST.
// The endpoint also serves the trading pairs, whose trades would be silently ignored.
func ValidateFundingSymbol(symbol string) error {
	if len(symbol) < 2 || symbol[0] != 'f' {
		return fmt.Errorf("%q is not a bitfinex funding symbol, expecting a symbol like fUST", symbol)
	}

	return nil
}
