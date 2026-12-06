-- +goose Up
-- A valuation can be typed as a NAV (the default) or as the total PnL of the position on that date. A PnL entry still stores
-- a NAV (value / quantity) so every total keeps one path; entry_mode and pnl_input remember what the user typed.
ALTER TABLE investment_valuations
    ADD COLUMN entry_mode text NOT NULL DEFAULT 'NAV' CHECK (entry_mode IN ('NAV', 'PNL')),
    ADD COLUMN pnl_input  numeric(28,8),
    ADD CONSTRAINT investment_valuations_pnl_input_chk CHECK ((entry_mode = 'PNL') = (pnl_input IS NOT NULL));

-- +goose Down
ALTER TABLE investment_valuations
    DROP CONSTRAINT investment_valuations_pnl_input_chk,
    DROP COLUMN pnl_input,
    DROP COLUMN entry_mode;
