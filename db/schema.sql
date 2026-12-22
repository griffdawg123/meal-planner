PRAGMA foreign_keys = ON;

BEGIN;

CREATE TABLE IF NOT EXISTS household (
    id                   TEXT PRIMARY KEY
                               CHECK (id <> ''),
    name                 TEXT NOT NULL
                               CHECK (name = trim(name) AND name <> ''),
    timezone             TEXT NOT NULL
                               CHECK (timezone = trim(timezone) AND timezone <> ''),
    created_by_member_id TEXT NOT NULL
                               CHECK (created_by_member_id <> ''),
    created_at           TEXT NOT NULL
                               DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    FOREIGN KEY (id, created_by_member_id)
        REFERENCES member (household_id, id)
        ON DELETE NO ACTION
        DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE IF NOT EXISTS member (
    id           TEXT PRIMARY KEY
                      CHECK (id <> ''),
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    name         TEXT NOT NULL
                      CHECK (name = trim(name) AND name <> ''),
    created_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    UNIQUE (household_id, id),
    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS preference (
    id           TEXT PRIMARY KEY
                      CHECK (id <> ''),
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    member_id    TEXT
                      CHECK (member_id IS NULL OR member_id <> ''),
    kind         TEXT NOT NULL
                      CHECK (kind IN ('hard', 'soft')),
    category     TEXT NOT NULL
                      CHECK (category IN (
                          'allergy',
                          'dietary_restriction',
                          'dislike',
                          'cuisine',
                          'budget',
                          'cooking_time'
                      )),
    value        TEXT NOT NULL
                      CHECK (value = trim(value) AND value <> ''),
    strength     INTEGER
                      CHECK (
                          (kind = 'hard' AND strength IS NULL)
                          OR (
                              kind = 'soft'
                              AND typeof(strength) = 'integer'
                              AND strength BETWEEN 1 AND 5
                          )
                      ),
    created_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE,
    FOREIGN KEY (household_id, member_id)
        REFERENCES member (household_id, id)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS staple (
    id           TEXT PRIMARY KEY
                      CHECK (id <> ''),
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    name         TEXT NOT NULL
                      CHECK (name = trim(name) AND name <> ''),
    created_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    UNIQUE (household_id, name),
    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS away_night (
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    member_id    TEXT NOT NULL
                      CHECK (member_id <> ''),
    night        TEXT NOT NULL
                      CHECK (typeof(night) = 'text' AND night IS date(night)),
    created_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    PRIMARY KEY (member_id, night),
    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE,
    FOREIGN KEY (household_id, member_id)
        REFERENCES member (household_id, id)
        ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS away_night_household_night
    ON away_night (household_id, night);

CREATE TABLE IF NOT EXISTS web_identity (
    email      TEXT PRIMARY KEY
                    CHECK (email = lower(trim(email)) AND email <> ''),
    member_id  TEXT NOT NULL UNIQUE
                    CHECK (member_id <> ''),
    created_at INTEGER NOT NULL
                    DEFAULT (unixepoch()),

    FOREIGN KEY (member_id)
        REFERENCES member (id)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS magic_link (
    token_hash BLOB NOT NULL PRIMARY KEY
                    CHECK (typeof(token_hash) = 'blob' AND length(token_hash) = 32),
    member_id  TEXT NOT NULL
                    CHECK (member_id <> ''),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
                    CHECK (expires_at > created_at),
    used_at    INTEGER,

    FOREIGN KEY (member_id)
        REFERENCES member (id)
        ON DELETE CASCADE
);

-- SQLite does not index foreign-key child columns, so without this every
-- ON DELETE CASCADE from member scans the whole table.
CREATE INDEX IF NOT EXISTS magic_link_member
    ON magic_link (member_id);

-- The periodic prune deletes expired links and used links with separate
-- statements (SQLite cannot serve the OR of the two with one index); these two
-- indexes let each find its rows without scanning the table.
CREATE INDEX IF NOT EXISTS magic_link_expires_at
    ON magic_link (expires_at);

CREATE INDEX IF NOT EXISTS magic_link_used
    ON magic_link (used_at) WHERE used_at IS NOT NULL;

-- Lifecycle rules live in a view and triggers rather than CHECK constraints
-- because CREATE TABLE IF NOT EXISTS cannot add constraints to an existing
-- table, whereas these are installed on existing databases as well.
--
-- invalid_magic_link is the single definition of those rules: it selects every
-- row that breaks them. The triggers below reject any write that leaves the
-- row in that view, and the cleanup DELETE discards rows already in it. The
-- view and triggers are dropped and recreated on every apply so that an
-- edited rule also takes effect on databases that already have the old one.
DROP TRIGGER IF EXISTS magic_link_valid_insert;
DROP TRIGGER IF EXISTS magic_link_valid_update;
DROP VIEW IF EXISTS invalid_magic_link;

CREATE VIEW invalid_magic_link AS
SELECT rowid AS link_rowid
FROM magic_link
WHERE typeof(token_hash) <> 'blob'
    OR length(token_hash) <> 32
    OR typeof(created_at) <> 'integer'
    OR typeof(expires_at) <> 'integer'
    OR expires_at <= created_at
    OR (used_at IS NOT NULL AND (
        typeof(used_at) <> 'integer'
        OR used_at < created_at
        OR used_at >= expires_at
    ));

-- AFTER triggers, so the view can inspect the stored row; RAISE(ABORT)
-- undoes the statement's changes.
CREATE TRIGGER magic_link_valid_insert
AFTER INSERT ON magic_link
WHEN EXISTS (SELECT 1 FROM invalid_magic_link WHERE link_rowid = NEW.rowid)
BEGIN
    SELECT RAISE(ABORT, 'invalid magic link lifecycle');
END;

CREATE TRIGGER magic_link_valid_update
AFTER UPDATE ON magic_link
WHEN EXISTS (SELECT 1 FROM invalid_magic_link WHERE link_rowid = NEW.rowid)
BEGIN
    SELECT RAISE(ABORT, 'invalid magic link lifecycle');
END;

CREATE TRIGGER IF NOT EXISTS magic_link_single_use
BEFORE UPDATE OF used_at ON magic_link
WHEN OLD.used_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'magic link has already been used');
END;

-- The triggers only guard future writes. Rows written before they existed
-- may break the same rules, and consuming one would then abort inside the
-- update trigger. Links are short-lived and reissued on request, so discard
-- any such row rather than repair it. After the first upgrade this matches
-- nothing, keeping the schema safe to reapply.
DELETE FROM magic_link
WHERE rowid IN (SELECT link_rowid FROM invalid_magic_link);

CREATE TABLE IF NOT EXISTS web_session (
    token_hash BLOB PRIMARY KEY
                    CHECK (length(token_hash) = 32),
    member_id  TEXT NOT NULL
                    CHECK (member_id <> ''),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
                    CHECK (expires_at > created_at),

    FOREIGN KEY (member_id)
        REFERENCES member (id)
        ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS web_session_member
    ON web_session (member_id);

-- Lets the periodic prune DELETE find expired rows without scanning the table.
CREATE INDEX IF NOT EXISTS web_session_expires_at
    ON web_session (expires_at);

-- Telegram identities are linked by a member first issuing a one-time code
-- from an authenticated interface and then sending it to the bot. These are
-- new tables, so their rules are CHECK constraints rather than triggers.
CREATE TABLE IF NOT EXISTS telegram_identity (
    telegram_user_id INTEGER NOT NULL PRIMARY KEY
                          CHECK (typeof(telegram_user_id) = 'integer' AND telegram_user_id > 0),
    member_id        TEXT NOT NULL UNIQUE
                          CHECK (member_id <> ''),
    linked_at        INTEGER NOT NULL
                          CHECK (typeof(linked_at) = 'integer'),

    FOREIGN KEY (member_id)
        REFERENCES member (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS telegram_link_code (
    code_hash  BLOB NOT NULL PRIMARY KEY
                    CHECK (typeof(code_hash) = 'blob' AND length(code_hash) = 32),
    member_id  TEXT NOT NULL
                    CHECK (member_id <> ''),
    created_at INTEGER NOT NULL
                    CHECK (typeof(created_at) = 'integer'),
    expires_at INTEGER NOT NULL
                    CHECK (typeof(expires_at) = 'integer' AND expires_at > created_at),
    used_at    INTEGER
                    CHECK (used_at IS NULL OR (
                        typeof(used_at) = 'integer'
                        AND used_at >= created_at
                        AND used_at < expires_at
                    )),

    FOREIGN KEY (member_id)
        REFERENCES member (id)
        ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS telegram_link_code_member
    ON telegram_link_code (member_id);

CREATE TRIGGER IF NOT EXISTS telegram_link_code_single_use
BEFORE UPDATE OF used_at ON telegram_link_code
WHEN OLD.used_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'telegram link code has already been used');
END;

-- Invalid link codes sent by each Telegram user within the current window,
-- so the service can refuse further guesses. Senders are usually unlinked,
-- so this table deliberately has no foreign key.
CREATE TABLE IF NOT EXISTS telegram_link_attempt (
    telegram_user_id  INTEGER NOT NULL PRIMARY KEY
                           CHECK (typeof(telegram_user_id) = 'integer' AND telegram_user_id > 0),
    failed_attempts   INTEGER NOT NULL
                           CHECK (typeof(failed_attempts) = 'integer' AND failed_attempts > 0),
    window_started_at INTEGER NOT NULL
                           CHECK (typeof(window_started_at) = 'integer')
) WITHOUT ROWID;

-- The current draft dinner for each household night: one row per night, replaced
-- when the night is revised.
CREATE TABLE IF NOT EXISTS draft_dinner (
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    night        TEXT NOT NULL
                      CHECK (typeof(night) = 'text' AND night IS date(night)),
    title        TEXT NOT NULL
                      CHECK (title <> ''),
    description  TEXT NOT NULL,
    updated_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    PRIMARY KEY (household_id, night),
    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

-- A household's own model provider, overriding the deployment's.
-- api_key_ref names where the API key is kept, never the key itself.
-- Custom (e.g. local OpenAI-compatible) providers may leave api_key_ref blank.
CREATE TABLE IF NOT EXISTS model_provider (
    household_id TEXT NOT NULL PRIMARY KEY
                      CHECK (household_id <> ''),
    provider     TEXT NOT NULL
                      DEFAULT ''
                      CHECK (provider IN ('', 'openai', 'openrouter', 'anthropic', 'custom')),
    base_url     TEXT NOT NULL
                      CHECK (base_url = trim(base_url) AND base_url <> ''),
    model        TEXT NOT NULL
                      CHECK (model = trim(model) AND model <> ''),
    api_key_ref  TEXT NOT NULL
                      DEFAULT '',
    -- Per-call timeout in seconds; 0 means the application default (60s).
    timeout_seconds INTEGER NOT NULL
                      DEFAULT 0
                      CHECK (timeout_seconds >= 0),
    updated_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    CHECK (
        api_key_ref GLOB 'env:?*'
        OR api_key_ref GLOB 'file:/?*'
        OR (provider = 'custom' AND api_key_ref = '')
    ),

    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

-- Household-scoped recipe book. Child tables store ordered ingredients,
-- ordered cooking steps, and preference tags (satisfies/conflicts).
CREATE TABLE IF NOT EXISTS recipe (
    id                  TEXT PRIMARY KEY
                             CHECK (id <> ''),
    household_id        TEXT NOT NULL
                             CHECK (household_id <> ''),
    title               TEXT NOT NULL
                             CHECK (title = trim(title) AND title <> ''),
    description         TEXT NOT NULL
                             DEFAULT '',
    portions            INTEGER NOT NULL
                             CHECK (typeof(portions) = 'integer' AND portions >= 1),
    source_type         TEXT NOT NULL
                             CHECK (source_type IN ('manual', 'imported', 'generated')),
    source_url          TEXT NOT NULL
                             DEFAULT '',
    source_author       TEXT NOT NULL
                             DEFAULT '',
    source_model        TEXT NOT NULL
                             DEFAULT '',
    source_generated_at TEXT NOT NULL
                             DEFAULT '',
    created_at          TEXT NOT NULL
                             DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at          TEXT NOT NULL
                             DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    CHECK (
        (
            source_type = 'manual'
            AND source_url = ''
            AND source_author = ''
            AND source_model = ''
            AND source_generated_at = ''
        )
        OR (
            source_type = 'imported'
            AND source_url = trim(source_url)
            AND source_url <> ''
            AND source_model = ''
            AND source_generated_at = ''
        )
        OR (
            source_type = 'generated'
            AND source_model = trim(source_model)
            AND source_model <> ''
            AND source_generated_at <> ''
            AND source_url = ''
            AND source_author = ''
        )
    ),
    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS recipe_household
    ON recipe (household_id);

CREATE TABLE IF NOT EXISTS recipe_ingredient (
    recipe_id TEXT NOT NULL
                   CHECK (recipe_id <> ''),
    position  INTEGER NOT NULL
                   CHECK (typeof(position) = 'integer' AND position >= 0),
    name      TEXT NOT NULL
                   CHECK (name = trim(name) AND name <> ''),
    quantity  REAL NOT NULL
                   CHECK (typeof(quantity) IN ('integer', 'real') AND quantity > 0),
    unit      TEXT NOT NULL
                   DEFAULT '',

    PRIMARY KEY (recipe_id, position),
    FOREIGN KEY (recipe_id)
        REFERENCES recipe (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS recipe_instruction (
    recipe_id TEXT NOT NULL
                   CHECK (recipe_id <> ''),
    position  INTEGER NOT NULL
                   CHECK (typeof(position) = 'integer' AND position >= 0),
    step      TEXT NOT NULL
                   CHECK (step = trim(step) AND step <> ''),

    PRIMARY KEY (recipe_id, position),
    FOREIGN KEY (recipe_id)
        REFERENCES recipe (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS recipe_tag (
    recipe_id TEXT NOT NULL
                   CHECK (recipe_id <> ''),
    kind      TEXT NOT NULL
                   CHECK (kind IN ('satisfies', 'conflicts')),
    value     TEXT NOT NULL
                   CHECK (value = trim(value) AND value <> ''),

    PRIMARY KEY (recipe_id, kind, value),
    FOREIGN KEY (recipe_id)
        REFERENCES recipe (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

-- A household's web chat thread, read back in insertion (rowid) order.
-- created_at is an RFC 3339 UTC timestamp with nanoseconds, as the API returns it.
CREATE TABLE IF NOT EXISTS web_chat_message (
    id           TEXT PRIMARY KEY
                      CHECK (id <> ''),
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    member_id    TEXT
                      CHECK (member_id IS NULL OR member_id <> ''),
    role         TEXT NOT NULL
                      CHECK (role IN ('user', 'assistant')),
    content      TEXT NOT NULL,
    created_at   TEXT NOT NULL
                      CHECK (created_at <> ''),

    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE,
    FOREIGN KEY (member_id)
        REFERENCES member (id)
        ON DELETE SET NULL
);

CREATE INDEX IF NOT EXISTS web_chat_message_household
    ON web_chat_message (household_id);

CREATE INDEX IF NOT EXISTS web_chat_message_member
    ON web_chat_message (member_id);

-- A household's weekly shopping lists. At most one is open at a time.
CREATE TABLE IF NOT EXISTS shopping_list (
    id           TEXT PRIMARY KEY
                      CHECK (id <> ''),
    household_id TEXT NOT NULL
                      CHECK (household_id <> ''),
    week         TEXT NOT NULL
                      CHECK (typeof(week) = 'text' AND week IS date(week)),
    status       TEXT NOT NULL
                      CHECK (status IN ('open', 'archived')),
    created_at   TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    UNIQUE (household_id, week),
    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS shopping_list_one_open
    ON shopping_list (household_id) WHERE status = 'open';

CREATE TABLE IF NOT EXISTS shopping_list_item (
    list_id  TEXT NOT NULL
                  CHECK (list_id <> ''),
    position INTEGER NOT NULL
                  CHECK (typeof(position) = 'integer' AND position >= 0),
    id       TEXT NOT NULL UNIQUE
                  CHECK (id <> ''),
    name     TEXT NOT NULL
                  CHECK (trim(name) <> ''),
    quantity REAL NOT NULL
                  CHECK (typeof(quantity) IN ('integer', 'real') AND quantity > 0),
    unit     TEXT NOT NULL
                  DEFAULT '',
    checked  INTEGER NOT NULL
                  CHECK (checked IN (0, 1)),
    origin   TEXT NOT NULL
                  CHECK (origin IN ('generated', 'manual')),

    PRIMARY KEY (list_id, position),
    FOREIGN KEY (list_id)
        REFERENCES shopping_list (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS shopping_list_item_source (
    item_id      TEXT NOT NULL
                      CHECK (item_id <> ''),
    position     INTEGER NOT NULL
                      CHECK (typeof(position) = 'integer' AND position >= 0),
    recipe_id    TEXT NOT NULL
                      CHECK (recipe_id <> ''),
    night        TEXT NOT NULL
                      CHECK (typeof(night) = 'text' AND night IS date(night)),
    dinner_title TEXT NOT NULL
                      DEFAULT '',

    PRIMARY KEY (item_id, position),
    FOREIGN KEY (item_id)
        REFERENCES shopping_list_item (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

-- The draft plan a household last confirmed, as a fingerprint of its dinners,
-- so confirming the same draft again is reported rather than repeated.
CREATE TABLE IF NOT EXISTS confirmed_plan (
    household_id TEXT NOT NULL PRIMARY KEY
                      CHECK (household_id <> ''),
    fingerprint  TEXT NOT NULL
                      CHECK (fingerprint <> ''),
    confirmed_at TEXT NOT NULL
                      DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

    FOREIGN KEY (household_id)
        REFERENCES household (id)
        ON DELETE CASCADE
) WITHOUT ROWID;

COMMIT;
