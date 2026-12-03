-- +goose Up
ALTER TABLE market_instruments DROP CONSTRAINT market_instruments_provider_check;
ALTER TABLE market_instruments
    ADD CONSTRAINT market_instruments_provider_check CHECK (provider IN ('CMC', 'MASSIVE', 'MARKETSTACK'));

-- +goose Down
DELETE FROM market_instruments WHERE provider = 'MARKETSTACK'
  AND id NOT IN (SELECT instrument_id FROM investments WHERE instrument_id IS NOT NULL);
ALTER TABLE market_instruments DROP CONSTRAINT market_instruments_provider_check;
ALTER TABLE market_instruments
    ADD CONSTRAINT market_instruments_provider_check CHECK (provider IN ('CMC', 'MASSIVE'));
