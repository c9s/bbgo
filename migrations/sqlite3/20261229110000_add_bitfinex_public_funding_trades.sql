-- +up
-- +begin
CREATE TABLE `bitfinex_public_funding_trades`
(
    `gid`         INTEGER PRIMARY KEY AUTOINCREMENT,

    `symbol`      TEXT        NOT NULL,
    `trade_id`    BIGINT      NOT NULL,
    `amount`      REAL        NOT NULL,
    `rate`        REAL        NOT NULL,
    `period`      INTEGER     NOT NULL,
    `time`        DATETIME(3) NOT NULL,

    `inserted_at` DATETIME(3) DEFAULT CURRENT_TIMESTAMP NOT NULL
);
-- +end

-- +begin
CREATE UNIQUE INDEX `uidx_bitfinex_public_funding_trades_symbol_trade_id` ON `bitfinex_public_funding_trades` (`symbol`, `trade_id`);
-- +end

-- +begin
CREATE INDEX `idx_bitfinex_public_funding_trades_symbol_time` ON `bitfinex_public_funding_trades` (`symbol`, `time`);
-- +end

-- +down

-- +begin
DROP INDEX IF EXISTS `idx_bitfinex_public_funding_trades_symbol_time`;
-- +end

-- +begin
DROP INDEX IF EXISTS `uidx_bitfinex_public_funding_trades_symbol_trade_id`;
-- +end

-- +begin
DROP TABLE IF EXISTS `bitfinex_public_funding_trades`;
-- +end
