CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE currencies (
    code  TEXT PRIMARY KEY,
    scale SMALLINT NOT NULL CHECK (scale BETWEEN 0 AND 12)
);

INSERT INTO currencies (code, scale) VALUES
    ('USD', 2), ('EUR', 2), ('GBP', 2), ('NGN', 2),
    ('KES', 2), ('ZAR', 2), ('JPY', 0), ('KWD', 3), ('BTC', 8);

CREATE TABLE accounts (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name           TEXT NOT NULL UNIQUE,
    type           TEXT NOT NULL CHECK (type IN ('asset','liability','equity','revenue','expense')),
    currency       TEXT NOT NULL REFERENCES currencies (code),
    balance_minor  BIGINT NOT NULL DEFAULT 0,
    allow_negative BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (id, currency)
);

CREATE TABLE transactions (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    reference  TEXT,
    narration  TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX transactions_reference_key
    ON transactions (reference) WHERE reference IS NOT NULL;

CREATE TABLE postings (
    id             BIGSERIAL PRIMARY KEY,
    transaction_id UUID NOT NULL REFERENCES transactions (id),
    account_id     UUID NOT NULL,
    currency       TEXT NOT NULL,
    amount_minor   BIGINT NOT NULL CHECK (amount_minor <> 0),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (account_id, currency) REFERENCES accounts (id, currency)
);

CREATE INDEX postings_account_idx ON postings (account_id, id);
CREATE INDEX postings_transaction_idx ON postings (transaction_id);

CREATE TABLE idempotency_keys (
    key                 TEXT PRIMARY KEY,
    request_fingerprint TEXT NOT NULL,
    transaction_id      UUID NOT NULL REFERENCES transactions (id),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- History cannot be rewritten. This fires even for the table owner.
CREATE FUNCTION deny_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'ledger: % on % is not permitted, entries are immutable', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$;

CREATE TRIGGER postings_immutable
    BEFORE UPDATE OR DELETE ON postings
    FOR EACH ROW EXECUTE FUNCTION deny_mutation();

CREATE TRIGGER transactions_immutable
    BEFORE UPDATE OR DELETE ON transactions
    FOR EACH ROW EXECUTE FUNCTION deny_mutation();

-- The only writer of accounts.balance_minor. SECURITY DEFINER so the
-- application role never needs UPDATE on accounts at all.
CREATE FUNCTION apply_posting_to_balance() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    new_balance       BIGINT;
    negatives_allowed BOOLEAN;
BEGIN
    UPDATE accounts
       SET balance_minor = balance_minor + NEW.amount_minor
     WHERE id = NEW.account_id
    RETURNING balance_minor, allow_negative
         INTO new_balance, negatives_allowed;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'ledger: account % does not exist', NEW.account_id;
    END IF;

    IF new_balance < 0 AND NOT negatives_allowed THEN
        RAISE EXCEPTION 'ledger: account % has insufficient funds, balance would be %',
            NEW.account_id, new_balance
            USING ERRCODE = 'check_violation';
    END IF;

    RETURN NEW;
END;
$$;

CREATE TRIGGER postings_apply_balance
    AFTER INSERT ON postings
    FOR EACH ROW EXECUTE FUNCTION apply_posting_to_balance();

-- The double-entry invariant, checked at COMMIT. Legs may be inserted
-- one at a time; the transaction simply cannot commit out of balance.
CREATE FUNCTION assert_transaction_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    leg_count INT;
    offending RECORD;
BEGIN
    SELECT count(*) INTO leg_count
      FROM postings WHERE transaction_id = NEW.transaction_id;

    IF leg_count < 2 THEN
        RAISE EXCEPTION 'ledger: transaction % has % posting(s), at least 2 are required',
            NEW.transaction_id, leg_count
            USING ERRCODE = 'check_violation';
    END IF;

    SELECT currency, sum(amount_minor) AS residual
      INTO offending
      FROM postings
     WHERE transaction_id = NEW.transaction_id
     GROUP BY currency
    HAVING sum(amount_minor) <> 0
     LIMIT 1;

    IF FOUND THEN
        RAISE EXCEPTION 'ledger: transaction % does not balance, residual % %',
            NEW.transaction_id, offending.residual, offending.currency
            USING ERRCODE = 'check_violation';
    END IF;

    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER postings_balanced
    AFTER INSERT ON postings
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION assert_transaction_balanced();