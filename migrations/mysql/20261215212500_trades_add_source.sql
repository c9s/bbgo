-- +up
-- source is where the execution feed first saw the trade: stream, rest or
-- reconcile. Trades written by bbgo sync, and the ones stored before this
-- migration, keep ''.
-- +begin
ALTER TABLE `trades` ADD COLUMN `source` VARCHAR(16) NOT NULL DEFAULT '';
-- +end

-- +down

-- +begin
ALTER TABLE `trades` DROP COLUMN `source`;
-- +end
