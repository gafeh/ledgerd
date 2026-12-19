-- The idempotency key must be claimed before the transaction row is
-- written, so that a replay never reaches the unique reference index.
-- Deferring the reference check lets both land in one commit.
ALTER TABLE idempotency_keys
    DROP CONSTRAINT idempotency_keys_transaction_id_fkey;

ALTER TABLE idempotency_keys
    ADD CONSTRAINT idempotency_keys_transaction_id_fkey
    FOREIGN KEY (transaction_id) REFERENCES transactions (id)
    DEFERRABLE INITIALLY DEFERRED;