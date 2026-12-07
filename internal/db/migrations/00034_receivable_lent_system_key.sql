-- +goose Up
-- Creating money owed to me (a RECEIVABLE) takes the lent amount out of a wallet. That outgoing
-- transaction is a TRANSFER tied to the asset (settlement_direction OUT) tagged RECEIVABLE_LENT,
-- so it is not mistaken for a repayment.
ALTER TABLE transactions DROP CONSTRAINT transactions_system_key_check;
ALTER TABLE transactions ADD CONSTRAINT transactions_system_key_check
    CHECK (system_key IS NULL OR system_key IN ('OPENING_BALANCE', 'BALANCE_TOP_UP', 'BALANCE_ADJUSTMENT', 'RECEIVABLE_LENT'));

-- +goose Down
ALTER TABLE transactions DROP CONSTRAINT transactions_system_key_check;
ALTER TABLE transactions ADD CONSTRAINT transactions_system_key_check
    CHECK (system_key IS NULL OR system_key IN ('OPENING_BALANCE', 'BALANCE_TOP_UP', 'BALANCE_ADJUSTMENT'));
