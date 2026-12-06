-- +goose Up
-- Purchases and sales of a fixed asset, recorded by hand with no wallet movement. cost_basis is what the asset cost;
-- a manual revaluation moves current_value only, so the gap between the two is the unrealised gain.
ALTER TABLE manual_assets ADD COLUMN cost_basis numeric(28,8) NOT NULL DEFAULT 0 CHECK (cost_basis >= 0);
-- Existing fixed assets start at a gain of 0.
UPDATE manual_assets SET cost_basis = current_value WHERE kind = 'FIXED_ASSET';

CREATE TABLE manual_asset_transactions (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    asset_id      uuid          NOT NULL REFERENCES manual_assets (id) ON DELETE CASCADE,
    kind          text          NOT NULL CHECK (kind IN ('BUY', 'SELL')),
    occurred_on   date          NOT NULL,
    -- BUY: what was paid. SELL: what was received.
    amount        numeric(28,8) NOT NULL CHECK (amount >= 0),
    -- SELL only: the part of the asset's current value that left, the cost that left with it and the gain on it.
    value_sold    numeric(28,8) CHECK (value_sold > 0),
    cost_removed  numeric(28,8),
    realized_gain numeric(28,8),
    note          text          CHECK (note IS NULL OR char_length(note) <= 1000),
    created_by_id uuid          NOT NULL REFERENCES users (id),
    created_at    timestamptz   NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT manual_asset_transactions_shape_chk CHECK (
        (kind = 'BUY'  AND amount > 0 AND value_sold IS NULL AND cost_removed IS NULL AND realized_gain IS NULL) OR
        (kind = 'SELL' AND value_sold IS NOT NULL AND cost_removed IS NOT NULL AND realized_gain IS NOT NULL))
);

CREATE INDEX manual_asset_transactions_asset_idx ON manual_asset_transactions (asset_id, occurred_on DESC, created_at DESC);

ALTER TABLE manual_asset_value_changes
    DROP CONSTRAINT manual_asset_value_changes_reason_check,
    ADD CONSTRAINT manual_asset_value_changes_reason_check CHECK (reason IN ('MANUAL', 'SETTLEMENT', 'TRANSACTION')),
    ADD COLUMN asset_transaction_id uuid REFERENCES manual_asset_transactions (id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE manual_asset_value_changes DROP COLUMN asset_transaction_id;
DELETE FROM manual_asset_value_changes WHERE reason = 'TRANSACTION';
ALTER TABLE manual_asset_value_changes
    DROP CONSTRAINT manual_asset_value_changes_reason_check,
    ADD CONSTRAINT manual_asset_value_changes_reason_check CHECK (reason IN ('MANUAL', 'SETTLEMENT'));
DROP TABLE manual_asset_transactions;
ALTER TABLE manual_assets DROP COLUMN cost_basis;
