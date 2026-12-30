package mysql

import (
	"github.com/c9s/rockhopper/v2"
)

// This migration was compiled from migrations/mysql/20261229110000_add_bitfinex_public_funding_trades.sql.
// The SQL statements are registered as data so they can be previewed in the
// console while the migration runs, exactly like a raw .sql migration.
func init() {
	AddStatementMigration("main", 20261229110000, "migrations/mysql/20261229110000_add_bitfinex_public_funding_trades.sql", true,
		[]rockhopper.Statement{
			{Direction: rockhopper.DirectionUp, SQL: "CREATE TABLE `bitfinex_public_funding_trades`\n(\n    `gid`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,\n    `symbol`      VARCHAR(16)     NOT NULL,\n    `trade_id`    BIGINT          NOT NULL,\n    `amount`      DECIMAL(24, 8)  NOT NULL,\n    `rate`        DECIMAL(20, 12) NOT NULL,\n    `period`      INT             NOT NULL,\n    `time`        DATETIME(3)     NOT NULL,\n    `inserted_at` DATETIME(3)     DEFAULT CURRENT_TIMESTAMP(3) NOT NULL,\n    PRIMARY KEY (`gid`),\n    UNIQUE KEY `uidx_bitfinex_public_funding_trades_symbol_trade_id` (`symbol`, `trade_id`),\n    KEY `idx_bitfinex_public_funding_trades_symbol_time` (`symbol`, `time`)\n);"},
		},
		[]rockhopper.Statement{
			{Direction: rockhopper.DirectionDown, SQL: "DROP TABLE IF EXISTS `bitfinex_public_funding_trades`;"},
		},
	)
}
