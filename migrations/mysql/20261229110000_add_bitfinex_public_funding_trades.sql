-- +up
-- +begin
CREATE TABLE `bitfinex_public_funding_trades`
(
    `gid`         BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,

    `symbol`      VARCHAR(16)     NOT NULL,
    `trade_id`    BIGINT          NOT NULL,
    `amount`      DECIMAL(24, 8)  NOT NULL,
    `rate`        DECIMAL(20, 12) NOT NULL,
    `period`      INT             NOT NULL,
    `time`        DATETIME(3)     NOT NULL,

    `inserted_at` DATETIME(3)     DEFAULT CURRENT_TIMESTAMP(3) NOT NULL,

    PRIMARY KEY (`gid`),
    UNIQUE KEY `uidx_bitfinex_public_funding_trades_symbol_trade_id` (`symbol`, `trade_id`),
    KEY `idx_bitfinex_public_funding_trades_symbol_time` (`symbol`, `time`)
);
-- +end

-- +down

-- +begin
DROP TABLE IF EXISTS `bitfinex_public_funding_trades`;
-- +end
