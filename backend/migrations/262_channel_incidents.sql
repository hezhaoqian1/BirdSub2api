-- Channel incidents diagnosed from real traffic (see docs/channel-incident-alerts.md).
-- One row per outage of an upstream channel on one model family. The row must
-- survive restarts and leader changes so that reminders, "recovered" messages
-- and the priority to restore keep working. account_id 0 / family 'egress' is
-- our own outbound network. Archived rows are kept for the daily digest.
CREATE TABLE IF NOT EXISTS channel_incidents (
    id          BIGSERIAL PRIMARY KEY,
    account_id  BIGINT       NOT NULL,
    family      VARCHAR(100) NOT NULL,
    opened_at   TIMESTAMPTZ  NOT NULL,
    last_bad_at TIMESTAMPTZ  NOT NULL,
    closed_at   TIMESTAMPTZ,
    archived    BOOLEAN      NOT NULL DEFAULT FALSE,
    state       JSONB        NOT NULL DEFAULT '{}'::jsonb,
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_channel_incidents_active
    ON channel_incidents (account_id, family) WHERE NOT archived;
CREATE INDEX IF NOT EXISTS idx_channel_incidents_opened_at
    ON channel_incidents (opened_at);

-- Latest TCP retransmission sample of every gateway instance. Each deploy gives
-- an instance a new static outbound IP, and one of them loses packets.
CREATE TABLE IF NOT EXISTS gateway_egress_health (
    instance_id  VARCHAR(64)      PRIMARY KEY,
    egress_ip    VARCHAR(64)      NOT NULL DEFAULT '',
    loss_percent DOUBLE PRECISION NOT NULL DEFAULT 0,
    segments     BIGINT           NOT NULL DEFAULT 0,
    bad_minutes  INT              NOT NULL DEFAULT 0,
    updated_at   TIMESTAMPTZ      NOT NULL DEFAULT NOW()
);
