DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ledger_app') THEN
        CREATE ROLE ledger_app LOGIN PASSWORD 'ledger_app';
    END IF;
END
$$;

GRANT USAGE ON SCHEMA public TO ledger_app;

GRANT SELECT ON currencies, accounts, transactions, postings, idempotency_keys TO ledger_app;

-- Note the column list: balance_minor is absent, so the role cannot
-- seed a balance at account creation. Only the trigger moves it.
GRANT INSERT (name, type, currency, allow_negative) ON accounts TO ledger_app;
GRANT INSERT ON transactions, postings, idempotency_keys TO ledger_app;
GRANT USAGE, SELECT ON SEQUENCE postings_id_seq TO ledger_app;

REVOKE UPDATE, DELETE, TRUNCATE ON accounts, transactions, postings, idempotency_keys FROM ledger_app;