-- +up
-- +begin
CREATE TABLE `fubon_futures_klines` LIKE `binance_klines`;
-- +end

-- +begin
ALTER TABLE `fubon_futures_klines` MODIFY COLUMN `symbol` VARCHAR(20) NOT NULL;
-- +end

-- +down

-- +begin
DROP TABLE `fubon_futures_klines`;
-- +end
