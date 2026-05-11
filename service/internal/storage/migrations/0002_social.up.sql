-- v2: friends + feed visibility + notifications.

-- Primary-wallet flag. Backfill: oldest wallet per user becomes primary.
ALTER TABLE wallets ADD COLUMN is_primary INTEGER NOT NULL DEFAULT 0;
UPDATE wallets SET is_primary = 1 WHERE id IN (
  SELECT id FROM wallets w1 WHERE created_at = (
    SELECT MIN(w2.created_at) FROM wallets w2 WHERE w2.user_id = w1.user_id
  )
);
CREATE UNIQUE INDEX idx_wallets_user_primary ON wallets(user_id) WHERE is_primary = 1;

-- Per-tx visibility. Existing rows backfill to 'friends'.
ALTER TABLE transactions ADD COLUMN visibility TEXT NOT NULL DEFAULT 'friends';

-- Friendships, single canonical row per pair (user_a < user_b).
CREATE TABLE friendships (
  user_a     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  user_b     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  status     TEXT NOT NULL,
  initiator  TEXT NOT NULL,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  PRIMARY KEY (user_a, user_b),
  CHECK (user_a < user_b)
);
CREATE INDEX idx_friendships_status_b ON friendships(user_b, status);
CREATE INDEX idx_friendships_status_a ON friendships(user_a, status);

-- Notifications. Persisted so unread counts survive SSE reconnects.
CREATE TABLE notifications (
  id         TEXT PRIMARY KEY,
  user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind       TEXT NOT NULL,
  payload    TEXT NOT NULL,
  read_at    DATETIME,
  created_at DATETIME NOT NULL
);
CREATE INDEX idx_notifications_user_unread ON notifications(user_id, created_at DESC) WHERE read_at IS NULL;
CREATE INDEX idx_notifications_user        ON notifications(user_id, created_at DESC);
