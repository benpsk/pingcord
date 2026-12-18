-- A watch now always means "all activity" in its repo (or the whole org), so
-- the level column goes. Existing new-prs and prs watches become all-activity
-- watches on the same repo. SQLite can't drop a column with a CHECK
-- constraint, so the table is rebuilt.
CREATE TABLE watchers_new (
    discord_id TEXT NOT NULL,
    repo       TEXT NOT NULL DEFAULT '' COLLATE NOCASE,
    created_by TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY (discord_id, repo)
);
INSERT INTO watchers_new (discord_id, repo, created_by, created_at)
    SELECT discord_id, repo, created_by, created_at FROM watchers;
DROP TABLE watchers;
ALTER TABLE watchers_new RENAME TO watchers;
