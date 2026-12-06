-- +goose Up
-- Planned recurring income (salary) and expenses (rent, subscriptions). A plan posts nothing by
-- itself: when next_due_date arrives it shows up as due and the user confirms (or skips) it.
CREATE TABLE recurring_plans (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id       uuid          NOT NULL REFERENCES spaces (id) ON DELETE CASCADE,
    kind           text          NOT NULL CHECK (kind IN ('INCOME', 'EXPENSE')),
    name           text          NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
    -- In the wallet's currency.
    amount         numeric(28,8) NOT NULL CHECK (amount > 0),
    wallet_id      uuid          NOT NULL REFERENCES wallets (id),
    category_id    uuid          REFERENCES categories (id),
    note           text,
    frequency      text          NOT NULL CHECK (frequency IN ('WEEKLY', 'MONTHLY', 'YEARLY')),
    -- MONTHLY only: 1..31; a short month runs on its last day.
    day_of_month   smallint      CHECK (day_of_month BETWEEN 1 AND 31),
    -- WEEKLY repeats on start_date's weekday, YEARLY on its month and day.
    start_date     date          NOT NULL,
    end_date       date          CHECK (end_date IS NULL OR end_date >= start_date),
    -- The last occurrence that was confirmed or skipped; scheduling never goes back to or before it.
    last_handled_date date,
    -- NULL once the plan has ended (the last occurrence was confirmed or skipped).
    next_due_date  date,
    is_active      boolean       NOT NULL DEFAULT true,
    created_by_id  uuid          NOT NULL REFERENCES users (id),
    created_at     timestamptz   NOT NULL DEFAULT now(),
    updated_at     timestamptz   NOT NULL DEFAULT now(),
    deleted_at     timestamptz,
    CHECK ((frequency = 'MONTHLY') = (day_of_month IS NOT NULL))
);

CREATE INDEX recurring_plans_space_idx ON recurring_plans (space_id, next_due_date) WHERE deleted_at IS NULL;

-- +goose Down
DROP TABLE recurring_plans;
