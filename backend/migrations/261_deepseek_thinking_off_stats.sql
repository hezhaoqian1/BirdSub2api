-- DeepSeek "thinking off" passive detection: every gateway replica counts, per
-- DeepSeek account / upstream model / user / 5-minute bucket, how many real
-- Chat Completions requests asked for thinking to be off and how many of those
-- the upstream answered with thinking anyway (reasoning content or reasoning
-- tokens). Replicas add their counts with UPSERT once a minute; the
-- security-alert leader reads the last few buckets and alerts. Kept for seven days.
CREATE TABLE IF NOT EXISTS deepseek_thinking_off_stats (
    account_id   BIGINT       NOT NULL,
    model        VARCHAR(100) NOT NULL,
    user_id      BIGINT       NOT NULL DEFAULT 0,
    bucket_start TIMESTAMPTZ  NOT NULL,
    responses    INTEGER      NOT NULL DEFAULT 0,
    leaked       INTEGER      NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, model, user_id, bucket_start)
);

CREATE INDEX IF NOT EXISTS deepseek_thinking_off_stats_bucket_idx
    ON deepseek_thinking_off_stats (bucket_start);
