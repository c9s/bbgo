package mysql

import (
	"github.com/c9s/rockhopper/v2"
)

// This migration was compiled from migrations/mysql/20261207120000_add_fubon_futures_klines.sql.
// The SQL statements are registered as data so they can be previewed in the
// console while the migration runs, exactly like a raw .sql migration.
func init() {
	AddStatementMigration("main", 20261207120000, "migrations/mysql/20261207120000_add_fubon_futures_klines.sql", true,
		[]rockhopper.Statement{
			{Direction: rockhopper.DirectionUp, SQL: "CREATE TABLE `fubon_futures_klines` LIKE `binance_klines`;"},
			{Direction: rockhopper.DirectionUp, SQL: "ALTER TABLE `fubon_futures_klines` MODIFY COLUMN `symbol` VARCHAR(20) NOT NULL;"},
		},
		[]rockhopper.Statement{
			{Direction: rockhopper.DirectionDown, SQL: "DROP TABLE `fubon_futures_klines`;"},
		},
	)
}
