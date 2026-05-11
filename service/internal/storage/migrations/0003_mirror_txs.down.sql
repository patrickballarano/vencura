-- Best-effort down. SQLite can't easily restore a column-level UNIQUE,
-- so we just drop the new index. Restoring the old constraint would
-- require dropping rows first if any duplicates exist.
DROP INDEX IF EXISTS idx_tx_hash;
