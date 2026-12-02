-- v0.1.1: optional per-target Threads reply_control ('' = omit, use the network default).
ALTER TABLE post_targets ADD COLUMN reply_control TEXT NOT NULL DEFAULT '';
