-- v3.1: drop UNIQUE(hash) on transactions to allow per-wallet mirror rows.
-- Each on-chain tx now has up to two persisted rows: one for the sender's
-- wallet (existing behavior) plus one for the recipient's wallet when the
-- recipient is a known VenCura wallet (internal transfer or send-to-friend).
--
-- SQLite can't drop a column-level UNIQUE in place; we rebuild the table.

CREATE TABLE transactions_new (
  id            TEXT PRIMARY KEY,
  wallet_id     TEXT NOT NULL REFERENCES wallets(id) ON DELETE CASCADE,
  hash          TEXT NOT NULL,
  from_addr     TEXT NOT NULL,
  to_addr       TEXT NOT NULL,
  amount        TEXT NOT NULL,
  token_address TEXT,
  kind          TEXT NOT NULL,
  status        TEXT NOT NULL,
  visibility    TEXT NOT NULL DEFAULT 'friends',
  block_number  INTEGER,
  gas_used      INTEGER,
  fee_wei       TEXT,
  error         TEXT,
  created_at    DATETIME NOT NULL,
  confirmed_at  DATETIME,
  UNIQUE(wallet_id, hash)
);

INSERT INTO transactions_new
  (id, wallet_id, hash, from_addr, to_addr, amount, token_address,
   kind, status, visibility, block_number, gas_used, fee_wei, error,
   created_at, confirmed_at)
SELECT id, wallet_id, hash, from_addr, to_addr, amount, token_address,
       kind, status, visibility, block_number, gas_used, fee_wei, error,
       created_at, confirmed_at
FROM transactions;

DROP INDEX IF EXISTS idx_tx_status_pending;
DROP INDEX IF EXISTS idx_tx_wallet_created;
DROP TABLE transactions;
ALTER TABLE transactions_new RENAME TO transactions;

CREATE INDEX idx_tx_wallet_created ON transactions(wallet_id, created_at DESC);
CREATE INDEX idx_tx_status_pending ON transactions(status) WHERE status = 'pending';
CREATE INDEX idx_tx_hash ON transactions(hash);
