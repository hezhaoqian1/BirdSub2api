-- On-chain stablecoin deposits (internal/cryptodeposit, docs/crypto-deposit.md).
-- Every user gets one fixed deposit address; any amount sent to it is credited
-- at a fixed rate and forwarded to the cold treasury by a keyless on-chain
-- forwarder. All tables are new; nothing existing is modified.

-- Derivation indexes are never reused: an index maps to exactly one address
-- for the lifetime of a hub contract. Index 0 is left for manual smoke tests.
CREATE SEQUENCE IF NOT EXISTS crypto_deposit_index_seq START 1;

-- One row per user per hub contract. `address` is derived from
-- (hub, init_code_hash, derivation_index); both anchors are stored so that an
-- address stays explainable after the hub is ever replaced.
CREATE TABLE IF NOT EXISTS crypto_deposit_addresses (
    id               BIGSERIAL   PRIMARY KEY,
    user_id          BIGINT      NOT NULL,
    derivation_index BIGINT      NOT NULL,
    address          VARCHAR(42) NOT NULL,
    hub              VARCHAR(42) NOT NULL,
    init_code_hash   VARCHAR(66) NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_crypto_deposit_addresses_address
    ON crypto_deposit_addresses (address);
CREATE UNIQUE INDEX IF NOT EXISTS uq_crypto_deposit_addresses_user_hub
    ON crypto_deposit_addresses (user_id, hub);
CREATE UNIQUE INDEX IF NOT EXISTS uq_crypto_deposit_addresses_hub_index
    ON crypto_deposit_addresses (hub, derivation_index);

-- One row per token Transfer log into a deposit address. (chain, tx_hash,
-- log_index) identifies a transfer, so re-scanning a block is harmless.
--   confirming -> credited | below_min | dropped
CREATE TABLE IF NOT EXISTS crypto_deposits (
    id               BIGSERIAL      PRIMARY KEY,
    chain            VARCHAR(20)    NOT NULL,
    tx_hash          VARCHAR(66)    NOT NULL,
    log_index        INT            NOT NULL,
    block_number     BIGINT         NOT NULL,
    block_hash       VARCHAR(66)    NOT NULL,
    token_symbol     VARCHAR(16)    NOT NULL,
    token_contract   VARCHAR(42)    NOT NULL,
    from_address     VARCHAR(42)    NOT NULL,
    to_address       VARCHAR(42)    NOT NULL,
    user_id          BIGINT         NOT NULL,
    amount_raw       NUMERIC(78,0)  NOT NULL,
    amount           NUMERIC(38,18) NOT NULL,
    status           VARCHAR(20)    NOT NULL DEFAULT 'confirming',
    credit_rate      NUMERIC(20,8),
    credit_amount    NUMERIC(20,2),
    payment_order_id BIGINT,
    swept            BOOLEAN        NOT NULL DEFAULT FALSE,
    sweep_id         BIGINT,
    fail_count       INT            NOT NULL DEFAULT 0,
    last_error       TEXT           NOT NULL DEFAULT '',
    detected_at      TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    credited_at      TIMESTAMPTZ,
    updated_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    CONSTRAINT crypto_deposits_status_check
        CHECK (status IN ('confirming', 'credited', 'below_min', 'dropped'))
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_crypto_deposits_chain_tx_log
    ON crypto_deposits (chain, tx_hash, log_index);
CREATE INDEX IF NOT EXISTS idx_crypto_deposits_user
    ON crypto_deposits (user_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_crypto_deposits_confirming
    ON crypto_deposits (chain, id) WHERE status = 'confirming';
CREATE INDEX IF NOT EXISTS idx_crypto_deposits_unswept
    ON crypto_deposits (chain, to_address, token_contract) WHERE NOT swept;
CREATE INDEX IF NOT EXISTS idx_crypto_deposits_detected_at
    ON crypto_deposits (detected_at);

-- One row per forwarding transaction signed by the gas-only operator key.
--   sent -> confirmed | failed
-- At most one row per chain is 'sent' at a time, which keeps the operator's
-- nonce strictly sequential.
CREATE TABLE IF NOT EXISTS crypto_sweeps (
    id               BIGSERIAL      PRIMARY KEY,
    chain            VARCHAR(20)    NOT NULL,
    address          VARCHAR(42)    NOT NULL,
    derivation_index BIGINT         NOT NULL,
    token_symbol     VARCHAR(16)    NOT NULL,
    token_contract   VARCHAR(42)    NOT NULL,
    amount           NUMERIC(38,18) NOT NULL,
    hub              VARCHAR(42)    NOT NULL,
    operator         VARCHAR(42)    NOT NULL,
    nonce            BIGINT         NOT NULL,
    gas_limit        BIGINT         NOT NULL,
    gas_price        NUMERIC(78,0)  NOT NULL,
    tx_hash          VARCHAR(66)    NOT NULL,
    raw_tx           TEXT           NOT NULL,
    status           VARCHAR(20)    NOT NULL DEFAULT 'sent',
    fee_native       NUMERIC(38,18),
    error            TEXT           NOT NULL DEFAULT '',
    created_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    confirmed_at     TIMESTAMPTZ,
    CONSTRAINT crypto_sweeps_status_check
        CHECK (status IN ('sent', 'confirmed', 'failed'))
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_crypto_sweeps_inflight
    ON crypto_sweeps (chain) WHERE status = 'sent';
CREATE INDEX IF NOT EXISTS idx_crypto_sweeps_created_at
    ON crypto_sweeps (chain, created_at);
CREATE INDEX IF NOT EXISTS idx_crypto_sweeps_address
    ON crypto_sweeps (chain, address, token_contract, created_at);

-- Scanner progress and the last hub self-check, shared by every instance.
CREATE TABLE IF NOT EXISTS crypto_chain_state (
    chain            VARCHAR(20)    PRIMARY KEY,
    cursor_block     BIGINT         NOT NULL DEFAULT 0,
    head_block       BIGINT         NOT NULL DEFAULT 0,
    -- When head_block last went up. A node that has stopped syncing keeps
    -- answering; this is what gives it away.
    head_moved_at    TIMESTAMPTZ    NOT NULL DEFAULT NOW(),
    -- Blocks up to here have been read a second time, by another provider.
    second_block     BIGINT         NOT NULL DEFAULT 0,
    -- A block range an admin asked to be read again, as far as it is still
    -- to do (rescan_to = 0: none). Kept apart from the cursor so that new
    -- deposits are found at once while an old range is being re-read.
    rescan_from      BIGINT         NOT NULL DEFAULT 0,
    rescan_to        BIGINT         NOT NULL DEFAULT 0,
    hub_status       JSONB          NOT NULL DEFAULT '{}'::jsonb,
    operator_balance NUMERIC(38,18),
    updated_at       TIMESTAMPTZ    NOT NULL DEFAULT NOW()
);
