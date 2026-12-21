-- Tie each exception to the user's org-wide watch, including on unlink.
CREATE TABLE watch_exclusions (
    discord_id TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT '' CHECK (scope = ''),
    repo TEXT NOT NULL COLLATE NOCASE CHECK (repo <> ''),
    PRIMARY KEY (discord_id, repo),
    FOREIGN KEY (discord_id, scope) REFERENCES watchers(discord_id, repo) ON DELETE CASCADE
);
