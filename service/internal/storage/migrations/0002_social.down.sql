-- Best-effort down. SQLite ALTER TABLE doesn't support DROP COLUMN cleanly;
-- a real rollback would rebuild wallets and transactions tables.
DROP INDEX IF EXISTS idx_notifications_user;
DROP INDEX IF EXISTS idx_notifications_user_unread;
DROP TABLE IF EXISTS notifications;

DROP INDEX IF EXISTS idx_friendships_status_a;
DROP INDEX IF EXISTS idx_friendships_status_b;
DROP TABLE IF EXISTS friendships;

DROP INDEX IF EXISTS idx_wallets_user_primary;
-- columns wallets.is_primary and transactions.visibility are intentionally
-- left in place; SQLite cannot drop them without a table rebuild.
