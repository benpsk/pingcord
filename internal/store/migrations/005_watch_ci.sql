-- Which CI run outcomes a watcher is pinged for, named as GitHub names a
-- run's conclusion: failure (the default), success, or both.
ALTER TABLE watchers ADD COLUMN ci TEXT NOT NULL DEFAULT 'failure'
    CHECK (ci IN ('failure', 'success', 'both'));
