-- Where CI runs (see internal/ciswitch). One row, created on first start.
CREATE TABLE ci_switch (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    mode TEXT NOT NULL CHECK (mode IN ('', 'github', 'ubicloud')), -- '' = not known yet
    reset_month TEXT NOT NULL,       -- last month switched back to GitHub, e.g. 2027-01
    retry_at TEXT NOT NULL,          -- when to try GitHub again early; '' = no plan
    pending INTEGER NOT NULL         -- 1 while some repos still need the change
);

-- Discord users pinged about CI switches; nobody here means the admins.
CREATE TABLE ci_notify (
    discord_id TEXT PRIMARY KEY,
    created_by TEXT NOT NULL,
    created_at TEXT NOT NULL
);
