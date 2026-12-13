CREATE TABLE IF NOT EXISTS media (
    id                     INTEGER PRIMARY KEY AUTOINCREMENT,
    media_id               VARCHAR(40) NOT NULL UNIQUE,
    user_id                BIGINT NOT NULL,
    source                 VARCHAR(16) NOT NULL,
    media_type             VARCHAR(64) NOT NULL,
    size                   BIGINT NOT NULL,
    width                  INTEGER NOT NULL DEFAULT 0,
    height                 INTEGER NOT NULL DEFAULT 0,
    object_key             VARCHAR(128) NOT NULL,
    sha256                 VARCHAR(64) NOT NULL,
    name                   VARCHAR(255) NOT NULL DEFAULT '',
    prompt                 TEXT NOT NULL DEFAULT '',
    origin_conversation_id VARCHAR(64) NOT NULL DEFAULT '',
    origin_message_id      VARCHAR(128) NOT NULL DEFAULT '',
    created_at             BIGINT NOT NULL,
    deleted_at             BIGINT NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_media_user ON media (user_id, deleted_at, id);
CREATE INDEX IF NOT EXISTS idx_media_user_sha256 ON media (user_id, sha256);
