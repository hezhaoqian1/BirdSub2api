-- Fork: hourly usage rollup over the full admin analytics dimension set.
--
-- The admin analytics endpoints (/admin/usage/stats, /admin/dashboard/{trend,
-- models,groups,accounts,users-ranking,users-trend,api-keys-trend,
-- user-breakdown}) aggregated raw usage_logs on every request. usage_logs grew
-- past 29M rows, so a 24h range with one group filter took 9-11s and a 30d
-- range hit the 30s client timeout.
--
-- Every reader takes whole hours below the published watermark from this table
-- and reads usage_logs only for the open tail (created_at >= closed_before).
-- Dimensions are stored pre-resolved so a reader filter is a plain equality:
--   requested_model / upstream_model  the COALESCE(NULLIF(TRIM(x),''), model)
--                                     expression (mapping = requested||' -> '||upstream)
--   request_type                      legacy rows folded with the same precedence as the
--                                     raw filter: 0 -> 3 (ws v2) / 2 (stream) / 1 (sync)
--   billing_mode                      legacy rows folded: '' -> image when image_count > 0 else token
--   upstream_model_mismatch           -1 = NULL, 0 = false, 1 = true
-- A day of production traffic has ~450 distinct combinations, so the table holds
-- roughly 3.5k rows per day (~320k rows for 90 days).
--
-- Filled by UsageAdminRollupService (repository/usage_admin_rollup.go): it
-- closes each UTC hour a few minutes after it ends, re-checks the last closed
-- hour once, walks history backwards from the current hour on first start, and
-- recomputes hours whose source rows were deleted or whose cost columns were
-- rewritten. Nothing is added to the usage_logs INSERT path.
--
-- covered_from/closed_before bound the complete window: hours in
-- [covered_from, closed_before) are complete in this table; NULL covered_from
-- means history is complete back to the oldest usage_logs row. This lets the
-- backfill start at the current hour and grow backwards, so recent ranges switch
-- over immediately instead of waiting for a forward walk of ~2200 hours.

CREATE TABLE IF NOT EXISTS usage_admin_hourly_rollups (
    bucket_start           TIMESTAMPTZ NOT NULL,
    user_id                BIGINT      NOT NULL,
    api_key_id             BIGINT      NOT NULL,
    account_id             BIGINT      NOT NULL,
    -- 0 when the log has no group (raw queries COALESCE group_id to 0 as well).
    group_id               BIGINT      NOT NULL,
    requested_model        TEXT        NOT NULL,
    upstream_model         TEXT        NOT NULL,
    -- 'unknown' when empty, same as the raw COALESCE(NULLIF(TRIM(x), ''), 'unknown').
    inbound_endpoint       TEXT        NOT NULL,
    upstream_endpoint      TEXT        NOT NULL,
    -- Effective request type: 1 sync, 2 stream, 3 ws v2, else the raw value.
    request_type           SMALLINT    NOT NULL,
    -- Raw stream flag, kept for the stream-only filter.
    stream                 BOOLEAN     NOT NULL,
    billing_type           SMALLINT    NOT NULL,
    -- Effective billing mode, legacy rows folded (see header).
    billing_mode           TEXT        NOT NULL,
    native_compaction_v2   BOOLEAN     NOT NULL,
    -- -1 = NULL, 0 = false, 1 = true.
    upstream_model_mismatch SMALLINT   NOT NULL,
    requests               BIGINT      NOT NULL DEFAULT 0,
    input_tokens           BIGINT      NOT NULL DEFAULT 0,
    output_tokens          BIGINT      NOT NULL DEFAULT 0,
    cache_creation_tokens  BIGINT      NOT NULL DEFAULT 0,
    cache_read_tokens      BIGINT      NOT NULL DEFAULT 0,
    total_cost             NUMERIC     NOT NULL DEFAULT 0,
    actual_cost            NUMERIC     NOT NULL DEFAULT 0,
    -- SUM(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)).
    account_cost           NUMERIC     NOT NULL DEFAULT 0,
    duration_ms_sum        BIGINT      NOT NULL DEFAULT 0,
    duration_ms_count      BIGINT      NOT NULL DEFAULT 0,
    PRIMARY KEY (
        bucket_start, group_id, user_id, api_key_id, account_id,
        requested_model, upstream_model, inbound_endpoint, upstream_endpoint,
        request_type, stream, billing_type, billing_mode,
        native_compaction_v2, upstream_model_mismatch
    )
);

-- The admin UI filters by group most often; the PK prefix already serves
-- unfiltered time-range reads.
CREATE INDEX IF NOT EXISTS idx_usage_admin_hourly_rollups_group
    ON usage_admin_hourly_rollups (group_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_usage_admin_hourly_rollups_user
    ON usage_admin_hourly_rollups (user_id, bucket_start);

-- Single-row watermark. Hours in [covered_from, closed_before) are complete in
-- the rollup; NULL covered_from means history is complete back to the oldest
-- usage_logs row and NULL closed_before means the sync has not run yet, in which
-- case readers use raw usage_logs only.
CREATE TABLE IF NOT EXISTS usage_admin_rollup_state (
    id            SMALLINT    PRIMARY KEY CHECK (id = 1),
    covered_from  TIMESTAMPTZ,
    closed_before TIMESTAMPTZ,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO usage_admin_rollup_state (id, covered_from, closed_before)
VALUES (1, NULL, NULL)
ON CONFLICT (id) DO NOTHING;

-- Hours whose source rows were deleted (retention, admin usage cleanup) or whose
-- cost columns were rewritten (profit cost backfill). The job recomputes each
-- listed hour once it is inside the complete window.
CREATE TABLE IF NOT EXISTS usage_admin_rollup_dirty_hours (
    bucket_start TIMESTAMPTZ PRIMARY KEY,
    marked_at    TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

-- Statement-level, so a 10k-row retention batch costs one small upsert.
-- A failure here must never block the DELETE itself (retention, admin cleanup),
-- so it only raises a warning; the hour then stays stale until rebuilt.
CREATE OR REPLACE FUNCTION mark_usage_admin_rollup_dirty_after_delete()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    BEGIN
        INSERT INTO usage_admin_rollup_dirty_hours (bucket_start, marked_at)
        SELECT h.bucket_start, clock_timestamp()
        FROM (
            SELECT DISTINCT date_trunc('hour', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start
            FROM deleted_usage_logs
        ) h
        ON CONFLICT (bucket_start) DO UPDATE SET marked_at = EXCLUDED.marked_at;
    EXCEPTION WHEN OTHERS THEN
        RAISE WARNING 'usage admin rollup: mark dirty hours failed: %', SQLERRM;
    END;
    RETURN NULL;
END;
$$;

-- Cost columns are the only ones rewritten in place in production (profit cost
-- backfill: account_rate_multiplier), so any UPDATE of a row must re-mark its
-- hour. Both sides are marked because created_at itself can be corrected.
CREATE OR REPLACE FUNCTION mark_usage_admin_rollup_dirty_after_update()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    BEGIN
        INSERT INTO usage_admin_rollup_dirty_hours (bucket_start, marked_at)
        SELECT h.bucket_start, clock_timestamp()
        FROM (
            SELECT date_trunc('hour', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start
            FROM old_usage_logs
            UNION
            SELECT date_trunc('hour', created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket_start
            FROM new_usage_logs
        ) h
        ON CONFLICT (bucket_start) DO UPDATE SET marked_at = EXCLUDED.marked_at;
    EXCEPTION WHEN OTHERS THEN
        RAISE WARNING 'usage admin rollup: mark dirty hours failed: %', SQLERRM;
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
          AND tgname = 'usage_logs_admin_rollup_dirty_delete'
    ) THEN
        CREATE TRIGGER usage_logs_admin_rollup_dirty_delete
        AFTER DELETE ON usage_logs
        REFERENCING OLD TABLE AS deleted_usage_logs
        FOR EACH STATEMENT
        EXECUTE FUNCTION mark_usage_admin_rollup_dirty_after_delete();
    END IF;

    IF NOT EXISTS (
        SELECT 1
        FROM pg_trigger
        WHERE tgrelid = 'usage_logs'::regclass
          AND tgname = 'usage_logs_admin_rollup_dirty_update'
    ) THEN
        CREATE TRIGGER usage_logs_admin_rollup_dirty_update
        AFTER UPDATE ON usage_logs
        REFERENCING OLD TABLE AS old_usage_logs NEW TABLE AS new_usage_logs
        FOR EACH STATEMENT
        EXECUTE FUNCTION mark_usage_admin_rollup_dirty_after_update();
    END IF;
END;
$$;
