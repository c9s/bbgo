package sqlite3

import (
	"github.com/c9s/rockhopper/v2"
)

// This migration was compiled from migrations/sqlite3/20261229110000_add_bitfinex_public_funding_trades.sql.
// The SQL statements are registered as data so they can be previewed in the
// console while the migration runs, exactly like a raw .sql migration.
func init() {
	AddStatementMigration("main", 20261229110000, "migrations/sqlite3/20261229110000_add_bitfinex_public_funding_trades.sql", true,
		[]rockhopper.Statement{
			{Direction: rockhopper.DirectionUp, SQL: "CREATE TABLE `bitfinex_public_funding_trades`\n(\n    `gid`         INTEGER PRIMARY KEY AUTOINCREMENT,\n    `symbol`      TEXT        NOT NULL,\n    `trade_id`    BIGINT      NOT NULL,\n    `amount`      REAL        NOT NULL,\n    `rate`        REAL        NOT NULL,\n    `period`      INTEGER     NOT NULL,\n    `time`        DATETIME(3) NOT NULL,\n    `inserted_at` DATETIME(3) DEFAULT CURRENT_TIMESTAMP NOT NULL\n);"},
			{Direction: rockhopper.DirectionUp, SQL: "CREATE UNIQUE INDEX `uidx_bitfinex_public_funding_trades_symbol_trade_id` ON `bitfinex_public_funding_trades` (`symbol`, `trade_id`);"},
			{Direction: rockhopper.DirectionUp, SQL: "CREATE INDEX `idx_bitfinex_public_funding_trades_symbol_time` ON `bitfinex_public_funding_trades` (`symbol`, `time`);"},
		},
		[]rockhopper.Statement{
			{Direction: rockhopper.DirectionDown, SQL: "DROP INDEX IF EXISTS `idx_bitfinex_public_funding_trades_symbol_time`;"},
			{Direction: rockhopper.DirectionDown, SQL: "DROP INDEX IF EXISTS `uidx_bitfinex_public_funding_trades_symbol_trade_id`;"},
			{Direction: rockhopper.DirectionDown, SQL: "DROP TABLE IF EXISTS `bitfinex_public_funding_trades`;"},
		},
	)
}
