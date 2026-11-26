-- Fork: hourly usage rollup per API key for the user-facing usage stats
-- (/usage/dashboard/stats, /usage/dashboard/api-keys-usage, /v1/usage).
--
-- Those endpoints summed raw usage_logs per user/key on every request. With
-- usage_logs at ~21M rows, a user with 150k rows took ~14s and heavy users hit
-- the 30s client timeout. Readers now take closed hours from this table and only
-- read raw usage_logs for the open tail (created_at >= closed_before).
--
-- The table is filled by a background job (UsageKeyRollupService): it closes
-- each UTC hour a few minutes after it ends, re-checks the last closed hour once,
-- and recomputes hours listed in usage_key_rollup_dirty_hours. Nothing is added
-- to the usage_logs INSERT path.

CREATE TABLE IF NOT EXISTS usage_key_hourly_rollups (
    bucket_start          TIMESTAMPTZ NOT NULL,
    api_key_id            BIGINT      NOT NULL,
    user_id               BIGINT      NOT NULL,
    -- Requested model, same expression as the default model dimension:
    -- COALESCE(NULLIF(TRIM(requested_model), ''), model).
    model                 TEXT        NOT NULL,
    -- Effective platform (group platform, else account platform), '' if unknown.
    platform              TEXT        NOT NULL,
    -- actual_cost > 0 (the "success" filter used by the per-platform breakdown).
    has_cost              BOOLEAN     NOT NULL,
    requests              BIGINT      NOT NULL DEFAULT 0,
    input_tokens          BIGINT      NOT NULL DEFAULT 0,
    output_tokens         BIGINT      NOT NULL DEFAULT 0,
    cache_creation_tokens BIGINT      NOT NULL DEFAULT 0,
    cache_read_tokens     BIGINT      NOT NULL DEFAULT 0,
    total_cost            NUMERIC     NOT NULL DEFAULT 0,
    actual_cost           NUMERIC     NOT NULL DEFAULT 0,
    duration_ms_sum       BIGINT      NOT NULL DEFAULT 0,
    duration_ms_count     BIGINT      NOT NULL DEFAULT 0,
    PRIMARY KEY (api_key_id, bucket_start, user_id, model, platform, has_cost)
);

CREATE INDEX IF NOT EXISTS idx_usage_key_hourly_rollups_user_bucket
    ON usage_key_hourly_rollups (user_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_usage_key_hourly_rollups_bucket
    ON usage_key_hourly_rollups (bucket_start);

-- Single-row watermark. Buckets with bucket_start < closed_before are complete;
-- NULL means the backfill has not started and readers use raw usage_logs only.
CREATE TABLE IF NOT EXISTS usage_key_rollup_state (
    id            SMALLINT    PRIMARY KEY CHECK (id = 1),
    closed_before TIMESTAMPTZ,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO usage_key_rollup_state (id, closed_before)
VALUES (1, NULL)
ON CONFLICT (id) DO NOTHING;

-- Hours whose source rows were deleted (retention cleanup, admin usage cleanup).
-- The job recomputes each listed hour once it is below closed_before.
CREATE TABLE IF NOT EXISTS usage_key_rollup_dirty_hours (
    bucket_start TIMESTAMPTZ PRIMARY KEY,
    marked_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

-- Statement-level, so a 10k-row retention batch costs one small upsert.
-- A failure here must never block the DELETE itself (retention, admin cleanup),
-- so it only raises a warning; the hour then stays stale until rebuilt.
CREATE OR REPLACE FUNCTION mark_usage_key_rollup_dirty_after_delete()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    BEGIN
        INSERT INTO usage_key_rollup_dirty_hours (bucket_start, marked_at)
        SELECT h.bucket_start, clock_timestamp()
        FROM (
            SELECT DISTINCT date_trunc('hour', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start
            FROM deleted_usage_logs
        ) h
        ON CONFLICT (bucket_start) DO UPDATE SET marked_at = EXCLUDED.marked_at;
    EXCEPTION WHEN OTHERS THEN
        RAISE WARNING 'usage key rollup: mark dirty hours failed: %', SQLERRM;
    END;
    RETURN NULL;
END;
$$;

-- No DROP TRIGGER: it takes ACCESS EXCLUSIVE on usage_logs and would queue every
-- gateway read/write behind any long-running usage query. CREATE TRIGGER only
-- needs SHARE ROW EXCLUSIVE (waits for in-flight writes, not reads); the lock
-- timeout fails the migration instead of stalling writes if it cannot get it.
SET LOCAL lock_timeout = '10s';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_trigger
        WHERE tgrelid = 'usage_logs'::regclass
          AND tgname = 'usage_logs_key_rollup_dirty_delete'
    ) THEN
        CREATE TRIGGER usage_logs_key_rollup_dirty_delete
        AFTER DELETE ON usage_logs
        REFERENCING OLD TABLE AS deleted_usage_logs
        FOR EACH STATEMENT
        EXECUTE FUNCTION mark_usage_key_rollup_dirty_after_delete();
    END IF;
END;
$$;
