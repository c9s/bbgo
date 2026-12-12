-- !txn
-- +up
-- +begin
CREATE TABLE `fubon_futures_klines`
(
    `gid`                    INTEGER PRIMARY KEY AUTOINCREMENT,
    `exchange`               VARCHAR(10)    NOT NULL,
    `start_time`             DATETIME(3)    NOT NULL,
    `end_time`               DATETIME(3)    NOT NULL,
    `interval`               VARCHAR(3)     NOT NULL,
    `symbol`                 VARCHAR(20)    NOT NULL,
    `open`                   DECIMAL(16, 8) NOT NULL,
    `high`                   DECIMAL(16, 8) NOT NULL,
    `low`                    DECIMAL(16, 8) NOT NULL,
    `close`                  DECIMAL(16, 8) NOT NULL DEFAULT 0.0,
    `volume`                 DECIMAL(16, 8) NOT NULL DEFAULT 0.0,
    `closed`                 BOOLEAN        NOT NULL DEFAULT TRUE,
    `last_trade_id`          INT            NOT NULL DEFAULT 0,
    `num_trades`             INT            NOT NULL DEFAULT 0,
    `quote_volume`           DECIMAL        NOT NULL DEFAULT 0.0,
    `taker_buy_base_volume`  DECIMAL        NOT NULL DEFAULT 0.0,
    `taker_buy_quote_volume` DECIMAL        NOT NULL DEFAULT 0.0
);
-- +end

-- +begin
CREATE INDEX `fubon_futures_klines_end_time_symbol_interval` ON `fubon_futures_klines` (`end_time`, `symbol`, `interval`);
-- +end

-- +begin
CREATE UNIQUE INDEX `idx_kline_fubon_futures_unique` ON `fubon_futures_klines` (`symbol`, `interval`, `start_time`);
-- +end

-- +down

-- +begin
DROP TABLE `fubon_futures_klines`;
-- +end
