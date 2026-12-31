-- 按用户临时开启的请求记录：排查「客户到底是怎么发的请求」时用。
-- 默认对所有人关闭；request_capture_users 里有未过期记录的用户才会写 request_captures。
CREATE TABLE IF NOT EXISTS request_capture_users (
    user_id    BIGINT      PRIMARY KEY,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_by BIGINT      NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- headers / snapshot 是有界的 JSON 文本（凭据已擦除，请求体最多保留首尾各 32KB），
-- 由后台任务按保留天数和每用户条数上限清理。
CREATE TABLE IF NOT EXISTS request_captures (
    id                BIGSERIAL    PRIMARY KEY,
    created_at        TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    user_id           BIGINT       NOT NULL,
    api_key_id        BIGINT       NOT NULL DEFAULT 0,
    group_id          BIGINT       NOT NULL DEFAULT 0,
    account_id        BIGINT       NOT NULL DEFAULT 0,
    client_request_id VARCHAR(64)  NOT NULL DEFAULT '',
    method            VARCHAR(10)  NOT NULL DEFAULT '',
    path              VARCHAR(255) NOT NULL DEFAULT '',
    model             VARCHAR(255) NOT NULL DEFAULT '',
    status_code       INT          NOT NULL DEFAULT 0,
    duration_ms       BIGINT       NOT NULL DEFAULT 0,
    body_bytes        BIGINT       NOT NULL DEFAULT 0,
    headers           TEXT         NOT NULL DEFAULT '',
    snapshot          TEXT         NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_request_captures_user_id ON request_captures (user_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_request_captures_created_at ON request_captures (created_at);
