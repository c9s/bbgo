-- +up
-- +begin
CREATE TABLE `fubon_futures_klines` LIKE `binance_klines`;
-- +end

-- +down

-- +begin
DROP TABLE `fubon_futures_klines`;
-- +end
