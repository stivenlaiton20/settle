-- The ledger schema.
--
-- The application already enforces every rule below. They are repeated here
-- because the database is the last thing standing between a bug and a
-- corrupted ledger, and because not every writer is the application: someone
-- will eventually open psql against production.

CREATE TABLE accounts (
    id         uuid        PRIMARY KEY,
    name       text        NOT NULL,
    kind       text        NOT NULL CHECK (kind IN ('customer', 'system')),
    currency   text        NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    balance    bigint      NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT customer_accounts_never_overdraw
        CHECK (kind = 'system' OR balance >= 0)
);

CREATE TABLE transfers (
    id              uuid        PRIMARY KEY,
    idempotency_key text        NOT NULL,
    request_hash    bytea       NOT NULL,
    kind            text        NOT NULL CHECK (kind IN ('transfer', 'settlement', 'reversal')),
    currency        text        NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    reference       text        NOT NULL DEFAULT '',
    reverses        uuid        REFERENCES transfers (id),
    created_at      timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT transfers_idempotency_key_unique UNIQUE (idempotency_key),
    CONSTRAINT reversals_name_what_they_reverse
        CHECK ((kind = 'reversal') = (reverses IS NOT NULL))
);

-- A transfer can be reversed once. Two concurrent reversals both pass the
-- application check; this index is what makes the second one fail.
CREATE UNIQUE INDEX transfers_reversed_once
    ON transfers (reverses)
    WHERE reverses IS NOT NULL;

CREATE TABLE entries (
    seq           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transfer_id   uuid        NOT NULL REFERENCES transfers (id),
    account_id    uuid        NOT NULL REFERENCES accounts (id),
    direction     text        NOT NULL CHECK (direction IN ('debit', 'credit')),
    amount        bigint      NOT NULL CHECK (amount > 0),
    balance_after bigint      NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT entries_one_per_account_per_transfer UNIQUE (transfer_id, account_id)
);

-- Statements read one account newest first.
CREATE INDEX entries_by_account ON entries (account_id, seq DESC);

-- Every transfer must balance. The check is deferred to commit because the
-- entries of a transfer are inserted one at a time, and after the first one
-- the transfer is, briefly and legitimately, unbalanced.
CREATE FUNCTION assert_transfer_balances() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    imbalance bigint;
BEGIN
    SELECT COALESCE(SUM(CASE direction WHEN 'credit' THEN amount ELSE -amount END), 0)
      INTO imbalance
      FROM entries
     WHERE transfer_id = NEW.transfer_id;

    IF imbalance <> 0 THEN
        RAISE EXCEPTION 'transfer % does not balance: off by %', NEW.transfer_id, imbalance
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER entries_balance_at_commit
    AFTER INSERT ON entries
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION assert_transfer_balances();

-- The ledger is append-only. Corrections are new transfers, never edits.
CREATE FUNCTION reject_ledger_rewrite() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% on % is not allowed: the ledger is append-only', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'restrict_violation';
END;
$$;

CREATE TRIGGER entries_append_only
    BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION reject_ledger_rewrite();

CREATE TRIGGER entries_no_truncate
    BEFORE TRUNCATE ON entries
    FOR EACH STATEMENT EXECUTE FUNCTION reject_ledger_rewrite();

CREATE TRIGGER transfers_append_only
    BEFORE UPDATE OR DELETE ON transfers
    FOR EACH ROW EXECUTE FUNCTION reject_ledger_rewrite();

-- Events waiting to be relayed. A row is written in the same transaction as
-- the transfer it describes, which is the whole point: the event exists if
-- and only if the transfer does.
CREATE TABLE outbox (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id     uuid        NOT NULL UNIQUE,
    event_type   text        NOT NULL,
    payload      jsonb       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);

-- The relay only ever looks for unpublished rows, and almost every row is
-- published. A partial index stays the size of the backlog, not the history.
CREATE INDEX outbox_pending ON outbox (id) WHERE published_at IS NULL;
