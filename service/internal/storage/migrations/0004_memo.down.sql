-- SQLite supports ALTER TABLE DROP COLUMN since 3.35; modernc.org/sqlite ships
-- a much newer engine than that, so this is fine.
ALTER TABLE transactions DROP COLUMN memo_on_chain;
ALTER TABLE transactions DROP COLUMN memo;
